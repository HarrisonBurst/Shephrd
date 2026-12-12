import { strict as assert } from "node:assert";
import { mkdtempSync, openSync, closeSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import settlement from "../../internal/execution/pi-settlement.ts";

test("signals only non-aborted final settlement and shuts down once", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "shephrd-settlement-"));
  const path = join(dir, "signal");
  const fd = openSync(path, "w");
  t.after(() => {
    closeSync(fd);
    rmSync(dir, { recursive: true });
  });
  const handlers = new Map<string, any>();
  const pi = { on: (name: string, handler: any) => handlers.set(name, handler) };
  const previous = process.env.SHEPHRD_PI_SETTLEMENT_FD;
  const token = process.env.SHEPHRD_RUN_TOKEN;
  t.after(() => {
    if (previous === undefined) delete process.env.SHEPHRD_PI_SETTLEMENT_FD;
    else process.env.SHEPHRD_PI_SETTLEMENT_FD = previous;
    if (token === undefined) delete process.env.SHEPHRD_RUN_TOKEN;
    else process.env.SHEPHRD_RUN_TOKEN = token;
  });
  process.env.SHEPHRD_PI_SETTLEMENT_FD = String(fd);
  delete process.env.SHEPHRD_RUN_TOKEN;
  settlement(pi as any);
  assert.equal(handlers.size, 0);
  process.env.SHEPHRD_RUN_TOKEN = "test";
  settlement(pi as any);
  assert.deepEqual([...handlers.keys()], ["agent_settled"]);

  let shutdowns = 0;
  const ctx = { shutdown: () => shutdowns++ };
  const handle = handlers.get("agent_settled");
  handle({ aborted: true }, ctx);
  assert.equal(readFileSync(path, "utf8"), "");
  assert.equal(shutdowns, 0);
  handle({ aborted: false }, ctx);
  handle({ aborted: false }, ctx);
  assert.equal(readFileSync(path, "utf8"), "S");
  assert.equal(shutdowns, 1);
});
