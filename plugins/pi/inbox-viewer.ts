import { spawn } from "node:child_process";
import { isAbsolute } from "node:path";
import type { InboxViewer } from "./inbox-client.ts";

export class ViewerDenied extends Error {}

export function cliViewer(source: NodeJS.ProcessEnv): InboxViewer | undefined {
  const { SHEPHRD_PI_BIN: bin, SHEPHRD_PI_CONFIG: config, SHEPHRD_PI_VIEWER: viewer } = source;
  const passive = source.SHEPHRD_PI_PASSIVE_FILE;
  if (passive !== undefined && (viewer !== undefined || !isAbsolute(passive) || !isAbsolute(source.SHEPHRD_CONFIG ?? ""))) return;
  const credential = viewer ?? passive;
  if (!bin || !isAbsolute(bin) || !config || !isAbsolute(config) || !credential ||
      (credential !== "ssh" && !isAbsolute(credential))) return;
  const env: NodeJS.ProcessEnv = { SHEPHRD_CONFIG: config };
  for (const key of ["HOME", "PATH", "USER", "LOGNAME", "XDG_DATA_HOME", "XDG_STATE_HOME"]) env[key] = source[key];
  if (credential === "ssh") env.SSH_AUTH_SOCK = source.SSH_AUTH_SOCK;
  else env.SHEPHRD_VIEWER_FILE = credential;

  async function* lines(args: string[], signal: AbortSignal) {
    signal.throwIfAborted();
    const child = spawn(bin!, ["inbox", ...args], { env, stdio: ["ignore", "pipe", "pipe"], detached: true });
    let closed = false;
    function kill() {
      if (!closed && child.pid) {
        try { process.kill(-child.pid, "SIGKILL"); } catch { child.kill("SIGKILL"); }
      }
    }
    const exit = new Promise<number | null>(resolve => {
      child.on("error", () => resolve(null));
      child.once("close", code => {
        closed = true;
        resolve(code);
      });
    });
    let diagnostics = "";
    child.stderr.setEncoding("utf8").on("data", chunk => { diagnostics = (diagnostics + chunk).slice(-16384); });
    child.stderr.on("error", kill);
    const deadline = setTimeout(kill, 45000);
    process.once("exit", kill);
    signal.addEventListener("abort", kill, { once: true });
    try {
      const decoder = new TextDecoder("utf-8", { fatal: true });
      let partial = "";
      for await (const chunk of child.stdout) {
        const parts = decoder.decode(chunk, { stream: true }).split("\n");
        parts[0] = partial + parts[0];
        partial = parts.pop()!;
        for (const line of parts) {
          signal.throwIfAborted();
          deadline.refresh();
          yield line;
        }
      }
      const code = await exit;
      if (code !== 0) {
        for (const line of diagnostics.split("\n")) {
          let error;
          try { error = JSON.parse(line)?.error; } catch { continue; }
          if (error?.kind === "viewer_denied") throw new ViewerDenied();
        }
        throw new Error("Inbox command failed");
      }
      signal.throwIfAborted();
      if (partial || decoder.decode()) throw new Error("Incomplete inbox frame");
    } finally {
      clearTimeout(deadline);
      signal.removeEventListener("abort", kill);
      process.off("exit", kill);
      kill();
    }
  }

  return {
    watch: signal => lines(["view", "--watch"], signal),
    async markRead(id, rev, signal) {
      let response: string | undefined;
      for await (const line of lines(["mark", String(id), "read", "--rev", rev], signal)) {
        if (response !== undefined) throw new Error("Extra mark response");
        response = line;
      }
      return JSON.parse(response ?? "");
    },
  };
}
