import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Text, visibleWidth, matchesKey, truncateToWidth, wrapTextWithAnsi } from "@earendil-works/pi-tui";
import { createShephrdInbox, type Presentation } from "./inbox-client.ts";
import type { Preference } from "./inbox-ui.ts";
import { attempt, report } from "./inbox-persistent.ts";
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
  if (env.SHEPHRD_RUN_TOKEN !== undefined) return;
  pi.registerEntryRenderer<{ header: string }>(attempt, (entry, _, theme) =>
    new Text(theme.fg("accent", entry.data?.header ?? "Shephrd"), 0, 0));
  const automated = new Set<string>();
  let handling = false;
  function observe(message: import("@earendil-works/pi-agent-core").AgentMessage) {
    if (message.role === "user") handling = false;
    if (message.role === "custom" && message.customType === report) handling = true;
    if (message.role !== "assistant") return;
    for (const block of message.content) {
      if (block.type !== "toolCall") continue;
      if (handling) automated.add(block.id);
      else automated.delete(block.id);
    }
  }
  function restore(_: unknown, ctx: import("@earendil-works/pi-coding-agent").ExtensionContext) {
    automated.clear();
    for (const entry of ctx.sessionManager.getBranch()) {
      if (entry.type === "custom_message") handling = entry.customType === report;
      if (entry.type === "message") observe(entry.message);
    }
    handling = false;
  }
  pi.on("session_start", restore);
  pi.on("session_tree", restore);
  pi.on("message_start", event => observe(event.message));
  pi.on("message_update", event => observe(event.message));
  pi.on("message_end", event => observe(event.message));
  pi.on("agent_settled", () => { handling = false; });
  pi.registerToolRenderer((name, next) => {
    const base = next();
    if (!base?.renderCall || !base.renderResult) return base;
    return {
      ...base,
      renderCall(args, theme, ctx) {
        if (!automated.has(ctx.toolCallId) || ctx.expanded || ctx.isError) return base.renderCall!(args, theme, ctx);
        return new Text(theme.fg("dim", name), 0, 0);
      },
      renderResult(result, options, theme, ctx) {
        if (!automated.has(ctx.toolCallId) || ctx.expanded || ctx.isError) return base.renderResult!(result, options, theme, ctx);
        return new Text("", 0, 0);
      },
    };
  });
  const viewer = cliViewer(env);
  createShephrdInbox(viewer && { env, viewer, presentation: display(pi) })(pi);
}
