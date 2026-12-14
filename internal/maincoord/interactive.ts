import { existsSync, statSync, writeSync } from "node:fs";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export default function (pi: ExtensionAPI) {
  let active = false;
  let submitted = false;
  function send(event: string) {
    try {
      writeSync(3, event + "\n");
    } catch {
      active = false;
    }
  }
  function cancel() {
    submitted = false;
    send("cancel");
  }
  pi.on("session_start", (event, ctx) => {
    active = (event.reason === "startup" || event.reason === "reload") &&
      ctx.sessionManager.getSessionFile() === process.env.SHEPHRD_MAIN_SESSION;
    cancel();
  });
  pi.on("input", (event, ctx) => {
    cancel();
    const path = ctx.sessionManager.getSessionFile();
    if (!active || !path || event.text.length > 8192 || event.source !== "interactive" || event.streamingBehavior || event.images?.length) return;
    submitted = true;
    send(JSON.stringify({ input: event.text, submitted: Date.now(), size: existsSync(path) ? statSync(path).size : 0 }));
  });
  pi.on("agent_start", (_, ctx) => {
    if (!submitted || !ctx.model) return cancel();
    submitted = false;
    send("running " + ctx.model.provider + "/" + ctx.model.id);
  });
  pi.on("agent_settled", (event, ctx) => {
    if (event.aborted || ctx.hasPendingMessages()) return cancel();
    send("settled");
  });
  function preventReplacement() {
    cancel();
    return { cancel: true };
  }
  pi.on("session_before_switch", preventReplacement);
  pi.on("session_before_fork", preventReplacement);
  pi.on("session_before_tree", cancel);
  pi.on("session_before_compact", cancel);
  pi.on("session_shutdown", cancel);
  pi.on("model_select", cancel);
  pi.on("user_bash", cancel);
}
