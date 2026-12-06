// The palette, in a real browser (CI's palette step; roadmap 12.4):
//   node ui/palette.check.js
// It opens the page as ui/topbar.check.js does (the page's files from
// static/, the CDN files from their npm packages, the API from the answers
// below) at 1280 px in light mode and 375 px in dark mode, and checks that
// "/" opens the box without typing itself, results show with their
// matches marked and their data as text (never HTML), the arrows go
// round, Enter opens the chosen result and closes the box, "/" typed in a
// field is only typed, Esc closes and gives focus back, and nothing
// scrolls sideways.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");
const { open, cdnFiles, GOOD } = require("./topbar.check.js");
const results = [
  { kind: "skill", title: "weekday-digest", detail: "Sends <b>the</b> digest & more.", route: ["skill", "weekday-digest"], score: 60, marks: [0, 8] },
  { kind: "schedule", title: "weekly", detail: "(echo \"the weekly digest\")", route: ["schedules"], score: 50, detailMarks: [11, 12] },
  { kind: "program", title: "(pipe (par (source \"weather\") (source \"carrier\")) (assess \"late\"))", route: ["run", "loom-abc", "r1"], at: "2026-12-01T10:00:00Z", score: 40, marks: [1, 2] },
  { kind: "run", title: "9aa33d5c0b1e4f6a8d7c9aa33d5c0b1e4f6a8d7c", detail: "(echo \"hi\")", route: ["run", "loom-abc", "r1"], at: "2026-12-01T10:00:00Z", score: 30, marks: [0, 1, 2] },
  { kind: "connector", title: "maps", detail: "https://maps.example/mcp", route: ["connectors"], score: 20, marks: [0] },
  { kind: "memory", title: "<img src=x onerror=alert(1)> Vegetarian.", route: ["memory"], score: 10, marks: [29, 30] },
];
(async () => {
  const cdn = cdnFiles();
  const browser = await chromium.launch();
  let checks = 0;
  for (const [width, scheme] of [[1280, "light"], [375, "dark"]]) {
    const answers = { ...GOOD, "/api/search": { query: "wd", results, stopped: ["Only the latest 200 records of this history were searched."] } };
    const { ctx, page, errors, asked } = await open(browser, cdn, { width, scheme, answers, hash: "#/" });
    await page.waitForSelector("main h2");
    assert.equal(await page.locator(".palette").count(), 0);
    await page.evaluate(() => document.activeElement && document.activeElement.blur());
    await page.keyboard.press("/");
    await page.waitForSelector(".palette input:focus");
    assert.equal(await page.inputValue(".palette input"), "", "the slash itself isn't typed");
    await page.keyboard.type("wd");
    await page.waitForSelector(".palette li");
    assert.equal(await page.locator(".palette li").count(), 6);
    assert.equal(await page.locator(".palette mark").first().textContent(), "w");
    assert.equal(await page.locator(".palette img").count(), 0, "data is never HTML");
    assert.ok((await page.locator(".palette li").nth(5).textContent()).includes("<img src=x onerror=alert(1)>"));
    const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    assert.equal(over, 0, "no sideways scroll");
    await page.keyboard.press("ArrowDown");
    assert.equal(await page.locator(".palette li[aria-selected=true]").getAttribute("id"), "palette-1");
    await page.keyboard.press("ArrowUp"); await page.keyboard.press("ArrowUp");
    assert.equal(await page.locator(".palette li[aria-selected=true]").getAttribute("id"), "palette-5");
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    await page.waitForFunction(() => location.hash === "#/skill/weekday-digest");
    // The box closes on the hashchange event, which comes a task after the
    // hash itself changes: wait for it to go, as long as a wait may take.
    await page.waitForSelector(".palette", { state: "detached" }).catch(() => assert.fail("choosing closes it"));
    assert.equal(await page.evaluate(() => location.hash), "#/skill/weekday-digest", "and stays where it went");
    // "/" in a field types; Esc closes and gives focus back.
    await page.evaluate(() => { location.hash = "#/"; });
    await page.waitForSelector("main textarea, main input");
    const field = page.locator("main textarea, main input").first();
    await field.focus(); await page.keyboard.type("a/b");
    assert.equal(await page.locator(".palette").count(), 0, "typing / in a field doesn't open it");
    await page.evaluate(() => document.activeElement.blur());
    await page.locator("header .brand").focus();
    await page.keyboard.press("/");
    await page.waitForSelector(".palette input:focus");
    await page.keyboard.press("Escape");
    assert.equal(await page.locator(".palette").count(), 0);
    assert.ok(await page.evaluate(() => document.activeElement.classList.contains("brand")), "focus goes back");
    assert.deepEqual(errors, []);
    assert.ok(asked.includes("/api/search"));
    await ctx.close();
    checks++;
  }
  await browser.close();
  console.log(`palette: ${checks} checks hold`);
})().catch((e) => { console.error("palette:", e.message); process.exit(1); });
