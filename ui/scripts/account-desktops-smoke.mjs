// Real workbench UI with isolated desktop-instances fixture. No request reaches personal data.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const base = process.env.CAGE_UI_URL || "http://127.0.0.1:5178";
const { browser, page, state, errors } = await createWorkbench({ url: base });

const accountA = "a".repeat(24);
const instanceA = "b".repeat(24);
const pendingB = "c".repeat(24);

const accounts = [
  { id: accountA, account_id: accountA, number: 1, label: "工作账号", running: false, dedicated: false },
];
let instances = [
  { id: "default", account_id: "f".repeat(24), number: 0, label: "默认 Desktop", running: true, dedicated: false },
  { id: instanceA, account_id: accountA, number: 1, label: "工作账号", running: false, dedicated: false },
  { id: pendingB, number: 0, label: "待登录 Desktop", running: false, dedicated: false },
];
const choices = new Map();
const starts = [];
let defaultStopped = 0;
let defaultRemoved = false;

try {
  state.status.ready = state.status.vm_running = true;
  state.status.account_desktops_supported = true;
  state.status.desktop_catalog_revision = 1;

  await page.route("**/api/claude-accounts*", route => route.fulfill({ json: {
    accounts: accounts.map(item => ({ ...item, source: "managed", status: "ready", email: "work@example.invalid" })),
    detection_status: "signed_out",
  }}));
  await page.route("**/api/claude-desktop/stop", async (route) => {
    defaultStopped++;
    const def = instances.find((item) => item.id === "default");
    if (def) def.running = false;
    return route.fulfill({ json: { id: "job-default-stop", running: false } });
  });

  const choiceJob = { id: "job-choice", kind: "desktop-instance-start", running: false, recovery: "desktop-profile-choice", error: "Choose data" };
  await page.route("**/api/agent/jobs/job-choice", route => route.fulfill({ json: choiceJob }));
  await page.route("**/api/desktop-instances**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api", "");
    if (path === "/desktop-instances/restore-default" && req.method() === "POST") {
      assert.deepEqual(req.postDataJSON(), {confirm:true});
      defaultRemoved = false;
      instances.push({id:"default", number:0, label:"默认 Desktop", running:false});
      return route.fulfill({json:instances.at(-1)});
    }
    if (path === "/desktop-instances" && req.method() === "GET") {
      return route.fulfill({ json: { supported: true, accounts, instances, redirects: {}, default_removed: defaultRemoved } });
    }
    if (path === "/desktop-instances" && req.method() === "POST") {
      const { account_id } = req.postDataJSON() || {};
      assert.equal(account_id, accountA);
      const acct = accounts.find((item) => item.id === account_id);
      const created = acct
        ? { id: "d".repeat(24), account_id: acct.id, number: acct.number, label: acct.label, running: false, dedicated: false }
        : { id: "e".repeat(24), number: 0, label: "待登录 Desktop", running: false, dedicated: false };
      instances = [...instances, created];
      return route.fulfill({ json: created });
    }
    const actionMatch = path.match(/^\/desktop-instances\/([^/]+)\/(start|stop|vnc-credentials)$/);
    if (actionMatch) {
      const [, id, action] = actionMatch;
      const target = instances.find((item) => item.id === id);
      if (!target) return route.fulfill({ status: 404, contentType: "text/plain", body: "Not found" });
      if (action === "vnc-credentials") return route.fulfill({ json: { password: "fixture1" } });
      if (action === "start" && (id === instanceA || id === pendingB)) {
        const { profile } = req.postDataJSON();
        starts.push([id, profile]);
        if (!choices.has(id) && !profile) {
          return route.fulfill({ json: { id: choiceJob.id, running: true } });
        }
        if (profile) choices.set(id, profile);
      }
      target.running = action === "start";
      return route.fulfill({ json: { id: "job-" + action, running: false } });
    }
    return route.fallback();
  });

  await page.reload();
  const desktopToggle = page.getByRole("button", { name: "Claude Desktop", exact: true });
  await desktopToggle.waitFor();
  await page.locator('.account-desktop-nav .sidebar-link[aria-expanded="false"]').waitFor();
  await desktopToggle.click();

  // The default desktop only exposes runtime actions.
  const defaultButton = page.getByRole("button", { name: "默认 Desktop", exact: true });
  await defaultButton.waitFor();
  await defaultButton.hover();
  const defaultActions = page.getByRole("group", { name: "默认 Desktop 的操作" });
  assert.equal(await defaultActions.getByRole("button", { name: /重命名|删除/ }).count(), 0);
  await defaultActions.getByRole("button", { name: "关闭", exact: true }).click();
  const stopDefaultDialog = page.getByRole("dialog", { name: "关闭 默认 Desktop？" });
  await stopDefaultDialog.getByRole("button", { name: "关闭应用", exact: true }).click();
  await stopDefaultDialog.waitFor({ state: "hidden" });
  assert.equal(defaultStopped, 1);
  await defaultButton.hover();
  assert.equal(await defaultActions.getByRole("button", { name: "关闭", exact: true }).count(), 0);

  // A canceled choice must leave both profiles intact and the instance stopped.
  const launch = page.getByRole("button", { name: "#01 工作账号 · 未启动", exact: true });
  await launch.click();
  const chooser = page.getByRole("dialog", { name: "打开 #01 工作账号 的 Claude Desktop" });
  await chooser.waitFor({ timeout: 5000 });
  const guidance = await chooser.innerText();
  assert.match(guidance, /提示登录.*尝试恢复登录/);
  assert.match(guidance, /正常聊天.*继续使用/);
  assert.match(guidance, /同一账号和组织.*本地 Code 会话/);
  assert.match(guidance, /普通聊天.*Claude 账号/);
  assert.doesNotMatch(guidance, /备份|本地记录/);
  const hideNames = value => page.evaluate(hidden => {
    const key = "cage-hide-claude-account-names";
    localStorage.setItem(key, hidden ? "1" : "0");
    window.dispatchEvent(new StorageEvent("storage", { key }));
  }, value);
  await hideNames(true);
  const masked = page.getByRole("dialog", { name: "打开 #01 Claude 账号 的 Claude Desktop" });
  await masked.waitFor();
  assert.doesNotMatch(await masked.innerText(), /工作账号/);
  await hideNames(false);
  await chooser.waitFor();
  await page.keyboard.press("Escape");
  await chooser.waitFor({ state: "hidden" });
  assert.deepEqual(starts, [[instanceA, undefined]]);
  assert.equal(instances[1].running, false);
  await launch.click();
  await chooser.getByRole("button", { name: "尝试恢复登录" }).click();

  // Account name changes update both the open pane and the sidebar.
  const pane = page.locator(`#desktop-pane-${instanceA}`);
  await pane.waitFor();
  assert.deepEqual(starts, [[instanceA, undefined], [instanceA, undefined], [instanceA, "legacy"]]);
  await page.getByRole("button", { name: "收起侧栏", exact: true }).click();
  await page.getByRole("button", { name: "展开侧栏", exact: true }).click();
  const runningRowButton = page.getByRole("button", { name: "#01 工作账号 · 运行中", exact: true });
  await runningRowButton.focus();
  await page.keyboard.press("Shift+F10");
  const instanceActions = page.getByRole("group", { name: "#01 工作账号 的操作" });
  assert.equal(await instanceActions.getByRole("button", { name: /重命名|删除/ }).count(), 0);
  assert(await instanceActions.getByRole("button", { name: "移出工作区，保持运行" }).evaluate(el => document.activeElement === el));
  accounts[0].label = "研发专用";
  state.status.desktop_catalog_revision++;
  await page.getByRole("button", { name: "#01 研发专用 · 运行中", exact: true }).waitFor();
  await page.getByRole("region", { name: "#01 研发专用", exact: true }).waitFor();

  // A legacy catalog with only a pending desktop can still restore the default.
  accounts[0].label = "工作账号";
  defaultRemoved = true;
  instances = instances.filter(item => item.id === pendingB);
  state.status.desktop_catalog_revision++;
  await pane.waitFor({ state: "detached" });
  // Pending desktop is now the sole remaining instance: sidebar collapses to a single flat Claude Desktop row.
  assert.equal(await page.locator(".account-desktop-list").count(), 0);
  const flatDesktopButton = page.getByRole("button", { name: "Claude Desktop", exact: true });
  await flatDesktopButton.waitFor();
  assert.equal(await flatDesktopButton.getAttribute("aria-expanded"), null);
  assert.equal(await flatDesktopButton.getAttribute("title"), "Claude Desktop · 待登录 Desktop");

  // Clicking the flat row opens the sole remaining instance directly.
  await flatDesktopButton.click();
  await page.getByRole("dialog").getByRole("button", { name: "继续使用" }).click();
  const pendingPane = page.locator(`#desktop-pane-${pendingB}`);
  await pendingPane.waitFor();
  assert.equal(choices.get(pendingB), "current");

  // Hovering the flat row shows only the stop action (no delete/rename).
  await flatDesktopButton.hover();
  const flatActions = page.getByRole("group", { name: "Claude Desktop 的操作" });
  await flatActions.getByRole("button", { name: "关闭应用", exact: true }).waitFor();
  assert.equal(await page.getByRole("button", { name: "新建 Desktop", exact: true }).count(), 0);
  assert.equal(await flatActions.getByRole("button", { name: "删除", exact: true }).count(), 0);
  assert.equal(await flatActions.getByRole("button", { name: "重命名", exact: true }).count(), 0);

  // The existing account card reopens its own Desktop after removal.
  const manage = page.getByRole("navigation", {name:"主导航"}).getByRole("button", { name: "Claude 账号管理", exact: true });
  await manage.click();
  await page.getByRole("button", { name: "打开 Desktop", exact: true }).click();
  await page.locator(".account-desktop-list").waitFor();
  await page.getByRole("button", { name: "#01 工作账号 · 运行中", exact: true }).waitFor();
  await page.getByRole("button", { name: "待登录 Desktop · 运行中", exact: true }).waitFor();

  await manage.click();
  await page.getByRole("button",{name:"恢复默认 Desktop",exact:true}).click();
  const restore = page.getByRole("dialog",{name:"恢复默认 Desktop",exact:true});
  await restore.getByRole("button",{name:"取消",exact:true}).click();
  assert.equal(defaultRemoved, true);
  await page.getByRole("button",{name:"恢复默认 Desktop",exact:true}).click();
  await restore.getByRole("button",{name:"恢复默认 Desktop",exact:true}).click();
  await restore.waitFor({state:"hidden"});
  assert.equal(defaultRemoved, false);
  assert.equal(instances.filter(d=>d.id==="default").length, 1);
  assert.deepEqual(errors, []);
  console.log("PASS: account name sync, default stop, flat single-instance mode, create-to-tree transition, and account preservation");
} finally {
  await browser.close();
}
