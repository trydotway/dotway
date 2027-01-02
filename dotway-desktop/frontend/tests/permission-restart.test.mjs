import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { transform } from "esbuild";

const source = await readFile(new URL("../src/permission-restart.ts", import.meta.url), "utf8");
const { code } = await transform(source, { loader: "ts", format: "esm", target: "es2022" });
const { restartedPermissionState, restartAvailability, restartOutcome } = await import("data:text/javascript;base64," + Buffer.from(code).toString("base64"));
const item = (id, state, restartRequired = false) => ({ id, state, restartRequired });
const screen = "screen_recording";
const access = "accessibility";

const cases = [
  ["both requested permissions are granted", [screen, access], [item(screen, "granted"), item(access, "granted")], "granted"],
  ["Screen Recording works with unrelated Accessibility denied", [screen], [item(screen, "granted"), item(access, "not_granted")], "granted"],
  ["revoked requested permission is not success", [screen], [item(screen, "not_granted"), item(access, "granted")], "not_granted"],
  ["one of two requested permissions was revoked", [screen, access], [item(screen, "granted"), item(access, "not_granted")], "not_granted"],
  ["empty response is not success", [screen], [], "waiting"],
  ["missing requested permission is not success", [screen], [item(access, "granted")], "waiting"],
  ["unknown answer is not success", [screen], [item(screen, "unknown")], "waiting"],
  ["old Agent still needs a restart", [screen], [item(screen, "granted", true)], "waiting"],
  ["no requested permission cannot confirm a restart", [], [item(screen, "granted")], "waiting"],
];

for (const [name, requested, permissions, want] of cases) {
  test(name, () => assert.equal(restartedPermissionState(requested, permissions), want));
}

const running = { serviceRunning: true, connectionPending: false, state: "Connected" };
const stopped = { serviceRunning: false, connectionPending: false, state: "Stopped" };
const connecting = { serviceRunning: true, connectionPending: true, state: "Connecting" };
const granted = [item(screen, "granted"), item(access, "granted")];

test("running Agent can restart even when all permissions are granted", () => {
  assert.deepEqual(restartAvailability(running, false, false, false), { visible: true, disabled: false });
});
test("stopped Agent cannot restart from this page", () => {
  assert.deepEqual(restartAvailability(stopped, false, false, false), { visible: false, disabled: true });
  assert.deepEqual(restartAvailability(stopped, true, false, false), { visible: true, disabled: true });
});
test("confirmation and disconnect/reconnect suppress duplicate requests", () => {
  for (const [status, restarting, confirming] of [[running, false, true], [running, true, false], [stopped, true, false], [connecting, false, false]]) {
    assert.deepEqual(restartAvailability(status, false, restarting, confirming), { visible: true, disabled: true });
  }
});
test("manual restart requires fresh connected running status without inventing a grant", () => {
  assert.equal(restartOutcome(false, running, [], granted), "waiting");
  assert.equal(restartOutcome(true, stopped, [], granted), "waiting");
  assert.equal(restartOutcome(true, connecting, [], granted), "waiting");
  assert.equal(restartOutcome(true, { ...running, state: "Connecting" }, [], granted), "waiting");
  assert.equal(restartOutcome(true, running, [], granted), "reconnected");
  assert.equal(restartOutcome(true, running, [], [item(screen, "not_granted")]), "reconnected");
});
test("permission-driven restart retains its requested permission checks", () => {
  assert.equal(restartOutcome(true, running, [screen], [item(screen, "granted", true)]), "waiting");
  assert.equal(restartOutcome(true, running, [screen], [item(screen, "not_granted")]), "not_granted");
  assert.equal(restartOutcome(true, running, [screen], [item(screen, "granted"), item(access, "not_granted")]), "granted");
});
test("macOS permissions renders one restart button below rows and calls existing service only after confirmation", async () => {
  const main = await readFile(new URL("../src/main.ts", import.meta.url), "utf8");
  assert.match(main, /\}\)\.join\(""\)\}\s*<\/div>\s*\$\{known\.length && restart\.visible/);
  assert.equal((main.match(/id="restart-agent"/g) ?? []).length, 1);
  assert.equal((main.match(/await UIService\.RestartAgent\(\)/g) ?? []).length, 1);
  assert.ok(main.indexOf('if (!await confirmed(t("Restart the Dotway Agent now?') < main.indexOf('await UIService.RestartAgent()'));
  assert.doesNotMatch(main, /if \(restartPermissionIDs\.length === 0\) return/);
});

test("restart strings and permissions page parse as TypeScript", async () => {
  for (const name of ["i18n.ts", "main.ts"]) {
    const text = await readFile(new URL("../src/" + name, import.meta.url), "utf8");
    await transform(text, { loader: "ts", format: "esm", target: "es2022" });
  }
});
