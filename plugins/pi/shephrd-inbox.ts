import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { visibleWidth, matchesKey, truncateToWidth, wrapTextWithAnsi } from "@earendil-works/pi-tui";
import { createShephrdInbox, type Presentation } from "./inbox-client.ts";
import type { Preference } from "./inbox-ui.ts";
import { cliViewer } from "./inbox-viewer.ts";

function display(pi: ExtensionAPI): Presentation {
  const preferences = new Map<number, Preference>();
  return {
    helpers: { visibleWidth, matchesKey, truncateToWidth, wrapTextWithAnsi },
    preferences,
    observeUnlocked(update) {
      let expiry: ReturnType<typeof setTimeout> | undefined;
      let active = true;
      const off = pi.events.on("shephrd:display", data => {
        if (!active) return;
        clearTimeout(expiry);
        expiry = undefined;
        preferences.clear();
        if (!data || typeof data !== "object" || !("unlocked" in data) || data.unlocked !== true) return update(false);
        if ("preferences" in data && data.preferences && typeof data.preferences === "object") {
          for (const [key, value] of Object.entries(data.preferences)) {
            if (/^[1-9]\d*$/.test(key) && Number.isSafeInteger(Number(key)) &&
                ["completion", "intervention", "background", "updates", "summary"].includes(value)) {
              preferences.set(Number(key), value);
            }
          }
        }
        const timer = setTimeout(() => {
          if (!active || expiry !== timer) return;
          preferences.clear();
          update(undefined);
        }, 3000);
        expiry = timer;
        update(true);
      });
      return () => {
        active = false;
        clearTimeout(expiry);
        preferences.clear();
        off();
      };
    },
  };
}

export default function (pi: ExtensionAPI) {
  const env = process.env;
  const viewer = cliViewer(env);
  createShephrdInbox(viewer && { env, viewer, presentation: display(pi) })(pi);
}
