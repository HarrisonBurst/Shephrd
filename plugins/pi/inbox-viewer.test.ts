import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { copyFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test, type TestContext } from "node:test";
import { setTimeout as wait } from "node:timers/promises";
import { cliViewer, ViewerDenied } from "./inbox-viewer.ts";

function fixture(t: TestContext) {
  const home = mkdtempSync(join(tmpdir(), "pi-inbox-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const config = join(home, "local.toml");
  const file = join(home, "viewer");
  const bin = join(home, "shephrd");
  const env = { PATH: home, HOME: home, SHEPHRD_PI_BIN: bin, SHEPHRD_PI_CONFIG: config, SHEPHRD_PI_VIEWER: file };
  const controller = new AbortController();
  t.after(() => controller.abort());
  return { home, config, file, bin, env, controller, signal: controller.signal };
}

test("viewer frames UTF-8, rejects truncation, strips authority and never replays a lost response", async t => {
  assert.equal(cliViewer({}), undefined);
  const { bin, env, signal, home } = fixture(t);
  writeFileSync(bin, `#!${process.execPath}
const fs = require('fs');
if (process.env.SHEPHRD_MAIN_TOKEN || process.env.SHEPHRD_CALL_TOKEN || process.env.SHEPHRD_RUN_TOKEN) process.exit(1);
if (process.argv[3] === 'mark') {
  fs.appendFileSync(process.env.HOME + '/marks', 'x');
  console.log('{}'); process.exitCode = 3;
} else {
  const data = Buffer.from('✓\\nsecond\\ntorn');
  process.stdout.write(data.subarray(0, 1));
  setTimeout(() => process.stdout.write(data.subarray(1)), 30);
}`, { mode: 0o700 });
  const viewer = cliViewer({ ...env, SHEPHRD_MAIN_TOKEN: "no", SHEPHRD_RUN_TOKEN: "no", SHEPHRD_CALL_TOKEN: "no" })!;
  const frames = [];
  await assert.rejects(async () => {
    for await (const line of viewer.watch(signal)) frames.push(line);
  }, /Incomplete/);
  assert.deepEqual(frames, ["✓", "second"]);
  await assert.rejects(viewer.markRead(2, "-", signal));
  assert.equal(readFileSync(join(home, "marks"), "utf8"), "x");
});

test("abort tears down a silent viewer and its transport child", async t => {
  const { bin, env, signal, controller } = fixture(t);
  writeFileSync(bin, `#!${process.execPath}
const child = require('node:child_process').spawn(process.execPath, ['-e', 'setTimeout(() => {}, 15000)']);
console.log(JSON.stringify([process.pid, child.pid]));`, { mode: 0o700 });
  const stream = cliViewer(env)!.watch(signal)[Symbol.asyncIterator]();
  const pids: number[] = JSON.parse((await stream.next()).value);
  const pending = stream.next();
  controller.abort();
  await assert.rejects(pending);
  await until(() => pids.every(pid => {
    try { process.kill(pid, 0); return false; } catch { return true; }
  }));
});

async function until(predicate: () => boolean) {
  for (let i = 0; i < 120; i++) {
    if (predicate()) return;
    await wait(50);
  }
  assert.fail(String(predicate));
}

for (const mode of process.env.SHEPHRD_TEST_PI_ROOT ? ["local", "ssh"] : ["local"]) test(
  `local CLI and forced-command SSH share exact reads, deny stale marks and revoke watches (${mode} viewer)`,
  { timeout: 45000 }, async t => {
  const { home, bin, config, file, env, signal } = fixture(t);
  execFileSync("go", ["build", "-o", bin, "./cmd/shephrd"]);
  const db = join(home, "store.db");
  writeFileSync(config, `host="fixture"\nstore=${JSON.stringify(db)}\n`);
  const cli = (...args: string[]) => JSON.parse(execFileSync(bin, ["inbox", ...args], {
    env: { HOME: home, SHEPHRD_CONFIG: config, PATH: home }, encoding: "utf8",
  }));
  const local = cli("viewer", "issue", "local", file);
  const remote = cli("viewer", "issue", "ssh");
  const sql = (input: string) => execFileSync("sqlite3", [db, ".timeout 3000", input], { encoding: "utf8" }).trim();
  const created = "2026-12-12T12:00:00Z";
  sql(`INSERT INTO tasks(id,root,depth,driver,role,title,objective,acceptance,deliverable,host,harness,model,state,reason,attempt,revision,milestone,created_at,updated_at)
    VALUES(1,1,0,'driver:main','worker','fixture','','','answer','fixture','pi','','running','',1,1,'','${created}','${created}');`);
  function notice(id: number, event: string, body: string) {
    sql(`INSERT INTO events(seq,name,task,caller,data,time) VALUES(${id * 100},'task.${event}',1,'fixture','{"body":"${body}","request":123}','${created}');
      INSERT INTO inbox_items(id,driver,task,event,state,created_at) VALUES(${id},'driver:main',1,${id * 100},'pending','${created}');`);
  }
  notice(1, "question", "approve?");
  const remoteConfig = join(home, "remote.toml");
  writeFileSync(remoteConfig, 'home="test-viewer"\n');
  const transport = (id: string) => writeFileSync(join(home, "ssh"), `#!/bin/sh
while [ "$#" -gt 2 ]; do shift; done
[ "$1" = test-viewer ] || exit 255
export SSH_ORIGINAL_COMMAND="$2" SHEPHRD_CONFIG="$HOME/local.toml"
exec "$HOME/shephrd" serve --as viewer:${id}
`, { mode: 0o700 });
  transport(remote.id);
  const a = cliViewer(env)!;
  const b = cliViewer({ ...env, SHEPHRD_PI_CONFIG: remoteConfig, SHEPHRD_PI_VIEWER: "ssh" })!;
  const stream = b.watch(signal)[Symbol.asyncIterator]();
  const first = async () => JSON.parse((await stream.next()).value).items[0];
  const question = await first();
  assert.equal(question.read, false);
  await assert.rejects(a.markRead(1, "wrong", signal));
  await assert.rejects(b.markRead(42, question.rev, signal));
  assert.deepEqual(await a.markRead(1, question.rev, signal), { id: 1, rev: question.rev, read: true });
  assert.deepEqual(await first(), { ...question, read: true });
  await b.markRead(1, question.rev, signal);
  cli("viewer", "revoke", remote.id);
  await assert.rejects(stream.next(), ViewerDenied);
  assert.equal(sql("SELECT state FROM inbox_items"), "pending");

  const root = process.env.SHEPHRD_TEST_PI_ROOT;
  if (!root) return t.diagnostic("Set SHEPHRD_TEST_PI_ROOT in an isolated environment for the Pi loader/TUI exercise");
  const viewer = mode === "local" ? local : cli("viewer", "issue", "ssh");
  if (mode === "ssh") transport(viewer.id);
  const path = process.env.PATH;
  Object.assign(process.env, env);
  if (mode === "ssh") Object.assign(process.env, { SHEPHRD_PI_CONFIG: remoteConfig, SHEPHRD_PI_VIEWER: "ssh" });
  const { loadExtensions } = await import(`${root}/dist/core/extensions/loader.js`);
  const { createEventBus } = await import(`${root}/dist/core/event-bus.js`);
  const { TuiAltScreen: TUI, Editor, getKeybindings } = await import(`${root}/node_modules/@earendil-works/pi-tui/dist/index.js`);
  for (const name of ["shephrd-inbox", "inbox-client", "inbox-ui", "inbox-viewer", "inbox-persistent"]) {
    copyFileSync(`plugins/pi/${name}.ts`, join(home, `${name}.ts`));
  }
  const bus = createEventBus();
  const loaded = await loadExtensions([join(home, "shephrd-inbox.ts")], home, bus);
  assert.deepEqual(loaded.errors, []);
  loaded.runtime.getAllTools = () => [];
  const extension = loaded.extensions[0];
  const tui = new TUI({ rows: 24, columns: 100, start() {}, stop() {}, write() {}, hideCursor() {}, showCursor() {} });
  const editor = new Editor(tui, { borderColor: (s: string) => s });
  editor.setText("draft");
  const transcript = Array.from({ length: 100 }, (_, i) => String(i));
  tui.addChild({ render: () => transcript, invalidate() {} });
  tui.addChild(editor);
  tui.setFocus(editor);
  let widget: any, overlay: any;
  const ctx = {
    mode: "tui", hasUI: true,
    sessionManager: { getSessionId: () => "test", getEntries: () => [], getBranch: () => [
      { type: "custom", customType: "shephrd-inbox-passive", data: { enabled: true, sessionId: "test" } },
    ] },
    ui: {
      setWidget(_name: string, factory: Function) { if (widget) tui.removeChild(widget); widget = factory?.(tui); if (widget) tui.addChild(widget); },
      custom(factory: Function, options: any) {
        assert.equal(options.overlay, true);
        return new Promise<void>(resolve => {
          overlay = factory(tui, { fg: (_: string, s: string) => s, bold: (s: string) => s }, getKeybindings(), () => { tui.hideOverlay(); resolve(); });
          tui.showOverlay(overlay, options.overlayOptions);
        });
      },
    },
  };
  const dispatch = async (name: string) => {
    for (const handler of extension.handlers.get(name)) await handler({}, ctx);
  };
  t.after(() => dispatch("session_shutdown"));
  process.env.PATH = path;
  await dispatch("session_start");
  await until(() => !!widget);
  tui.start();
  t.after(() => tui.stop());
  await until(() => tui.viewportTop >= 75);
  tui.scrollBy(-15);
  await until(() => tui.viewportTop > 0 && tui.viewportTop < 75);
  const scroll = tui.viewportTop;
  editor.handleInput("!");
  const streamTimer = setInterval(() => {
    transcript.push("streaming");
    tui.requestRender();
  }, 100);
  t.after(() => clearInterval(streamTimer));
  const status = () => widget.render(100)[0];
  assert.match(status(), /Persistent off/);
  const open = () => extension.shortcuts.get("f6").handler(ctx);
  const unknown = open();
  assert.match(overlay.render(80).join(" "), /Waiting on main/);
  overlay.handleInput("\r");
  assert.match(overlay.render(80).join(" "), /approve/);
  overlay.handleInput("\x1b[B");
  overlay.render(80);
  overlay.handleInput("\r");
  assert.match(overlay.render(80).join(" "), /Esc back/);
  overlay.handleInput("\x1b");
  overlay.handleInput("\x1b");
  await unknown;
  notice(2, "result", "private result");
  await until(() => status().includes("1 unread"));
  assert.doesNotMatch(status(), /private result/);
  const unlock = () => bus.emit("shephrd:display", { unlocked: true, preferences: { 123: "completion" } });
  unlock();
  const pulse = setInterval(unlock, 800);
  t.after(() => clearInterval(pulse));
  notice(4, "notify", "silent milestone");
  await until(() => status().includes("2 unread"));
  notice(3, "result", "completed");
  await until(() => status().includes("completed"));
  assert.equal(editor.focused, true);
  const closed = open();
  await until(() => !!overlay);
  assert.match(overlay.render(80).join(" "), /completed/);
  assert.equal(sql("SELECT read_rev FROM inbox_items WHERE id=3"), "");
  overlay.handleInput("\x1b[B");
  overlay.render(80);
  overlay.handleInput("\r");
  await until(() => sql("SELECT read_rev FROM inbox_items WHERE id=3") === "r300");
  bus.emit("shephrd:display", { unlocked: false });
  await closed;
  clearInterval(streamTimer);
  assert.equal(editor.getText(), "draft!");
  assert.equal(tui.viewportTop, scroll);
  assert.equal(editor.focused, true);
  clearInterval(pulse);
  await wait(3200);
  await open();
  assert.equal(tui.hasOverlay(), false);
  unlock();
  await wait(3200);
  notice(5, "result", "after expiry");
  await until(() => status().includes("3 unread"));
  const expired = open();
  assert.match(overlay.render(80).join(" "), /after expiry/);
  cli("viewer", "revoke", viewer.id);
  await until(() => !widget);
  await expired;
  overlay.handleInput("r");
  await open();
  assert.equal(tui.hasOverlay(), false);
  assert.equal(sql("SELECT read_rev FROM inbox_items WHERE id=5"), "");
  assert.equal(sql("SELECT state FROM inbox_items WHERE id=1"), "pending");
});
