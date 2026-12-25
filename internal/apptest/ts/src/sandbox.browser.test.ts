/**
 * The sandbox, in a browser.
 *
 * It is skipped unless `PDTEST_SANDBOX` is set, and the reason is what it
 * costs: a 65MB wasm build, a chromium, and a dev server. Those are worth a
 * minute in CI and are not worth them on every `npm test`.
 *
 * # Why it is not a unit test
 *
 * Because there is nothing here to unit test. Everything this file asserts is
 * true or false only in a page: whether the headers make `SharedArrayBuffer`
 * exist, whether the bundler resolves a worker, whether 65MB of Go starts,
 * whether calls travel a message port. The Go half already has tests and the
 * TypeScript half already has tests; what has never been checked is that the
 * two are the same program.
 *
 * Three things were wrong the first time this ran, and all three compiled,
 * linked and started -- see `../SANDBOX.md`.
 *
 * # Another sandbox than this checkout's
 *
 * `PDTEST_SANDBOX_WORKER` and `PDTEST_SANDBOX_WASM` name the two files of one,
 * and the pages start it instead: `../CONFORMANCE.md` says what it owes. What
 * is asserted of the stock server alone is behind `stock`.
 *
 * @module
 */

import { copyFile, mkdtemp, readFile, rm, utimes } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { brotliCompress, constants } from "node:zlib";
import { chromium, type Browser, type BrowserContext, type Page } from "playwright";
import type { Client, Transport } from "@connectrpc/connect";
import type { AssetClient } from "@lesomnus/payday/asset";
import type { Asset } from "@lesomnus/payday/pdpb";
import type { Boot, Opts, Server, State } from "@lesomnus/payday/sandbox";
import { createServer, type ViteDevServer } from "vite";
import { afterAll, beforeAll, describe, expect, it } from "vitest";

import type { StintService } from "../gen/app/stint_svc_pb.js";
import type { App } from "./client.js";
import type { Sandbox } from "./sandbox.js";

const enabled =
  process.env.PDTEST_SANDBOX !== undefined && process.env.PDTEST_SANDBOX !== "";
const port = 5177;

// The two files of another sandbox, both or neither: `setup` in `testsrv.ts`
// saw to that, and that each is there.
const other = {
  worker: process.env.PDTEST_SANDBOX_WORKER ?? "",
  wasm: process.env.PDTEST_SANDBOX_WASM ?? "",
};
const stock = other.worker === "";

// 127.0.0.1 rather than localhost, because vite binds one address family and
// `localhost` resolves to the other often enough to be a flake nobody enjoys
// finding -- the symptom is a server plainly listening and a fetch that never
// connects.
const origin = `http://127.0.0.1:${port}`;

describe.runIf(enabled)("the sandbox", () => {
  let vite: ViteDevServer;
  let browser: Browser;

  // What vite serves at the root, `app.wasm` in it. Another sandbox's module
  // is copied into a directory of its own, so that it is served exactly as
  // this one's is and the test that moves its mtime moves the copy's.
  let dir = fileURLToPath(new URL("../public", import.meta.url));

  beforeAll(async () => {
    if (!stock) {
      dir = await mkdtemp(join(tmpdir(), "payday-sandbox-"));
      await copyFile(other.wasm, join(dir, "app.wasm"));
    }

    // Vite in this process rather than a subprocess. Spawned as a CLI from
    // inside vitest it exits 1 with nothing on either stream, and the API
    // is what it is for -- it also means the config beside this file is the
    // one that applies, headers and all.
    vite = await createServer({
      server: {
        host: "127.0.0.1",
        port,
        strictPort: true,
        // Another sandbox's worker, and what it imports, lie outside this
        // checkout.
        ...(stock ? {} : { fs: { strict: false } }),
      },
      publicDir: dir,
      // In place of this app's worker, which `sandbox-server.ts` alone imports.
      ...(stock ? {} : { resolve: { alias: [{ find: /^.*\/sandbox-worker\.ts(?=\?|$)/, replacement: other.worker }] } }),
      plugins: [lengthless(join(dir, "app.wasm"))],
    });
    await vite.listen();

    browser = await chromium.launch();
  }, 180_000);

  afterAll(async () => {
    await browser?.close();
    await vite?.close();
    if (!stock) await rm(dir, { recursive: true, force: true });
  });

  // The pages take the viewer's theme, and a media query is the kind of thing
  // that goes back to a hardcoded colour in an edit about something else. This
  // one loads `/`, which starts no wasm, so it costs a page load.
  it.each(["dark", "light"] as const)(
    "is a %s page for a %s viewer",
    async (scheme) => {
      const page = await browser.newPage({ colorScheme: scheme });
      await page.goto(`${origin}/`, { waitUntil: "load" });

      const back = await page.evaluate(
        () => getComputedStyle(document.body).backgroundColor,
      );

      // Parsed rather than matched, because what matters is which side of the
      // middle it is on and not which grey was picked.
      const lit =
        (back.match(/\d+/g) ?? ["255"])
          .slice(0, 3)
          .reduce((a, v) => a + Number(v), 0) / 3;

      expect(lit, `${scheme}: ${back}`).toBeLessThan(
        scheme === "dark" ? 64 : 256,
      );
      expect(lit, `${scheme}: ${back}`).toBeGreaterThan(
        scheme === "dark" ? -1 : 192,
      );

      await page.close();
    },
    60_000,
  );

  // The second visit, which is the one that matters for a 72MB module: the
  // browser's own cache will not hold an entry that size, so without the Cache
  // API every reload is the whole download again. It is a page of its own
  // rather than an assertion in the one above, because what is being tested is
  // what a *reload* does -- one context, two loads.
  //
  // Removing the cache from `start` puts this back to `from: network`.
  it("reads the module back on the next visit", async () => {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();

    const from = async (): Promise<string> => {
      await page.goto(`${origin}/sandbox.html`, { waitUntil: "load" });
      await page.waitForFunction(
        () => (window as never as { __done?: boolean }).__done === true,
        null,
        { timeout: 240_000 },
      );

      const out =
        (await page.evaluate(
          () => (window as never as { __out?: string[] }).__out,
        )) ?? [];

      return out.find((v) => v.startsWith("from:")) ?? "nothing";
    };

    expect(await from()).toBe("from: network");
    expect(await from()).toBe("from: cache");

    await ctx.close();
  }, 300_000);

  it("serves the app the process serves", async () => {
    const page = await browser.newPage();
    const said: string[] = [];
    page.on("console", (m) => said.push(m.text()));

    await page.goto(`${origin}/sandbox.html`, { waitUntil: "load" });
    await page.waitForFunction(
      () => (window as never as { __done?: boolean }).__done === true,
      null,
      {
        timeout: 240_000,
      },
    );

    const out =
      (await page.evaluate(
        () => (window as never as { __out?: string[] }).__out,
      )) ?? [];
    const say = out.join("\n");

    // The module arriving, which is 72MB and the whole of a cold start: a
    // page with nothing to draw there looks hung. See `sandbox.html`.
    expect(say, said.join("\n")).toContain("progress ticks: many");
    expect(say).toContain("progress rises: true");
    expect(say).toContain("progress ends full: true");

    // The headers, which are the thing that fails confusingly.
    expect(say, said.join("\n")).toContain("crossOriginIsolated: true");
    expect(say).toContain("SharedArrayBuffer: function");

    // The whole app, in the page.
    expect(say, said.join("\n")).toContain("served");
    expect(say).toContain("tenant: acme");
    expect(say).toContain("robot: arm-01");
    expect(say).toContain("list: 1");
    expect(say).toContain("offline unary: unavailable");
    expect(say).toContain("offline watch: unavailable");
    expect(say).toContain("reconnected list: 1");

    // Calls at once, which a page makes and a process does not -- the database
    // is one worker thread here. See `sandbox.html` for what losing this looks
    // like, which is not a message about a lock.
    expect(say, said.join("\n")).toContain("at once read: 8");
    expect(say, said.join("\n")).toContain("at once write: 8");

    // The module was fetched, because this page had never been opened. The
    // second visit is a test of its own -- see below.
    expect(say, said.join("\n")).toContain("from: network");

    // And the wall, which is the same answer it gives over HTTP: a row this
    // caller may not see is a row the query did not match.
    expect(say).toContain("wall: not_found");

    // A file written inside the call reads back as the file the page's gate
    // claimed, and its bytes come back through the bridge.
    expect(say, said.join("\n")).toContain("file: ref manual.txt text/plain 19");
    expect(say).toContain("file download: how to keep a robot");

    // A few megabytes through `AssetClient`, given `box.assets`: uploaded,
    // claimed by a row, read back, downloaded -- the same bytes, and the
    // URL the server writes.
    expect(say, said.join("\n")).toContain(
      `upload: ref big.bin application/x-big ${3 << 20} application/x-big`,
    );
    expect(say).toContain("upload same bytes: true");
    expect(say).toContain("upload url: /files/<tenant>/sha256:<hex>");

    // A PNG shown in an <img> by the URL `AssetClient.src` made of it: a
    // `blob:` URL here, decoded to its 3x2 pixels, the file's digest beside
    // it, and gone once revoked. A client shaped as one against a server
    // answers the file's own URL and sends nothing for it.
    expect(say, said.join("\n")).toContain("picture: blob 3 2 true");
    expect(say).toContain("picture revoked: gone");
    expect(say).toContain("picture against a server: true 0");

    // Held to the server's limit, as over HTTP: an ask by the size it says,
    // and the bytes sent without asking, 413 before any is read.
    expect(say).toContain("over the limit: resource_exhausted");
    expect(say).toContain("over the limit sent: 413 resource_exhausted");

    // Admitted by the chain, as a call is: somebody it does not know is
    // refused both.
    expect(say).toContain("nobody upload: unauthenticated");
    expect(say).toContain("nobody download: unauthenticated");

    // And a transfer in flight when the page is disconnected ends as a call
    // in flight does, and the next one goes once it is back.
    expect(say).toContain("cut upload: unavailable");
    expect(say).toContain("after the cut: how to keep a robot");

    // And all of it in memory: a sandbox of a tab's own is handed no
    // directory, and the files it took went where its database is, which
    // leaves the origin's private file system as it found it.
    expect(
      await page.evaluate(async () => {
        const out: string[] = [];
        for await (const n of (
          (await navigator.storage.getDirectory()) as unknown as {
            keys(): AsyncIterable<string>;
          }
        ).keys())
          out.push(n);
        return out;
      }),
    ).toEqual([]);

    // A search, typed into the box as a person types one, through
    // `ResourceService/Search` in the page -- the search with no engine,
    // reading each type's List as this caller. `arm-01` is the robot the
    // script wrote.
    expect(say, said.join("\n")).toContain("search: ready");
    await page.locator("#query").pressSequentially("arm-01");
    await page.keyboard.press("Enter");
    await expect
      .poll(() => page.locator("#found").textContent(), { timeout: 30_000 })
      .toMatch(/^app\.Robot\tarm-01\t[0-9a-f]{8}-[0-9a-f-]{27}$/m);

    // The rest is the stock server's: another one writes what log it likes.
    if (!stock) return;

    // The server's own log, in the console, one line per call.
    //
    // `said` and not `__out`: these are not the page's, they are the Go
    // program's, and they arrive because `wasm/main.go` builds the telemetry
    // and hands the request logger to `drpc.NewServer`. Every one of those is
    // a line an app writes itself, and forgetting any of them is silent --
    // `otx.From` falls back to a provider that drops what it is given, so the
    // page works and the console stays empty.
    // Polled, because a console message is delivered asynchronously and
    // `__done` is the page saying it is finished, not the browser saying it has
    // reported everything the Go side wrote. On a cold start the difference is
    // invisible; on a cached one the whole run is over in a second and the last
    // lines have not arrived yet.
    await expect
      .poll(() => said.join("\n"), { timeout: 30_000 })
      .toContain("app.RobotService/");

    // The service and not the whole method name: the method is painted on its
    // own, so what the console is handed reads `app.RobotService/%cAdd` and
    // the name is split across a style boundary.
    const log = said.join("\n");

    // And painted, which is the other half. Go's stderr reaches the browser as
    // text, so a line a terminal would colour arrives with `[36m` in it unless
    // something translates: `pretty` defaults to mkot's `console` output here,
    // which turns the escapes into the `%c` and CSS a console reads. What
    // Playwright reports is the unsubstituted format followed by its
    // arguments, so both halves are here to assert on -- and an escape
    // surviving into it is what this catches.
    expect(log).toContain("%c");
    expect(log).toContain("color:");
    expect(log).not.toContain("[");
  }, 300_000);

  // A page of `boot.html`, ready to be asked to start.
  const booting = async (ctx?: BrowserContext): Promise<Page> => {
    const page = await (ctx ?? browser).newPage();
    await page.goto(`${origin}/boot.html`, { waitUntil: "load" });
    await page.waitForFunction(() => (window as never as BootWin).__ready === true, null, { timeout: 60_000 });
    return page;
  };
  // A start that ended before its first step was refused for what it was
  // given, which no test here asks for: it fails with the reason.
  const begin = async (page: Page, o: Begin = {}) => {
    const got = await page.evaluate((o) => (window as never as BootWin).__start(o), o);
    expect(got.told, `start was refused: ${got.failed}`).not.toEqual([]);
    return got;
  };

  // What a page is told while a sandbox starts, on the module the template's
  // build deploys: a `.br`, whose length no count can reach. `starting` has
  // to be said anyway, after the bytes and before `ready` -- and a call made
  // the moment `start` answers is answered.
  it("says it is starting when the module's length is not knowable, and is then ready", async () => {
    const page = await booting();
    for (const url of ["/encoded/app.wasm", "/chunked/app.wasm"]) {
      const got = await begin(page, { server: { url }, cache: false });
      expect(got, url).toMatchObject({ told: ["loading", "bytes ?", "compiling", "starting", "ready"], first: "acme", role: "solo" });
      await page.evaluate(() => (window as never as BootWin).__box.close());
    }
    // And a length that is knowable, for the difference.
    expect(await begin(page, { cache: false })).toMatchObject({ told: ["loading", "bytes n", "compiling", "starting", "ready"], first: "acme" });
    await page.close();
  }, 300_000);

  // A start that fails says why and leaves nothing behind it: the next one in
  // the same page starts as the first would have. Two ways to fail: a
  // `wasm_exec.js` that is not there, which only the stock server has, and a
  // ready timeout the program cannot meet -- which is also the option being
  // honoured. What each says is the stock worker's wording.
  it("rejects a start that fails with why, and starts again in the same page", async () => {
    const page = await booting();

    // Vite answers a path it has no file for with the page, so what the
    // worker reads as `wasm_exec.js` is HTML; a host that answers 404 is
    // told `GET /nowhere/wasm_exec.js failed`. Either is said at once, and
    // neither is the ready timeout.
    if (stock) {
      const missing = await begin(page, { server: { wasmExec: "/nowhere/wasm_exec.js" } });
      expect(missing.failed).toMatch(/Unexpected token '<'|GET \/nowhere\/wasm_exec\.js failed/);
      expect(missing.failed).not.toContain("drpcServe after");
      expect(missing.told).toEqual(["loading", "bytes n", "compiling", "starting"]);
    }

    const hurried = await begin(page, { readyTimeoutMs: 1 });
    expect(hurried.failed).toBeTruthy();
    expect(hurried.told.at(-1)).toBe("starting");
    if (stock) expect(hurried.failed).toContain("after 1 ms");

    // Neither left a worker behind.
    await expect.poll(() => page.workers().length, { timeout: 30_000 }).toBe(0);

    const patient = await begin(page, { readyTimeoutMs: 120_000 });
    expect(patient).toMatchObject({ first: "acme", role: "solo" });
    expect(page.workers().length).toBeGreaterThan(0);
    await page.close();
  }, 300_000);

  // A start abandoned -- as React's StrictMode abandons the first run of an
  // effect -- rejects with the reason and takes its worker with it, whether
  // it was reading the module or starting the server; the next start in the
  // page is a sandbox like any other.
  it("abandons a start and starts again in the same page", async () => {
    const ctx = await browser.newContext();
    const page = await booting(ctx);

    expect(await begin(page, { cache: false, abortOn: "loading" })).toMatchObject({ told: ["loading"], failed: "abandoned" });
    const starting = await begin(page, { abortOn: "starting" });
    expect(starting).toMatchObject({ failed: "abandoned" });
    expect(starting.told.at(-1)).toBe("starting");
    await expect.poll(() => page.workers().length, { timeout: 30_000 }).toBe(0);

    // Shared too: the lock it held is let go, so this start takes it.
    expect(await begin(page, { mode: "shared", name: "abandoned", abortOn: "starting" })).toMatchObject({ failed: "abandoned" });
    await expect.poll(() => page.workers().length, { timeout: 30_000 }).toBe(0);
    // Its worker, and the ones SQLite starts from it for the origin's file
    // system: none of them the abandoned start's, which were all gone above.
    expect(await begin(page, { mode: "shared", name: "abandoned" })).toMatchObject({ first: "acme", role: "leader" });
    expect(page.workers().length).toBeGreaterThan(0);
    await ctx.close();
  }, 300_000);

  // `start` answering is a server answering, in each place a tab can stand:
  // the first call made in the same turn is served, by a server of the tab's
  // own, by the one it leads, and through the relay to another tab's.
  it("answers the first call made the moment it starts, in a leader and a follower", async () => {
    const ctx = await browser.newContext();
    const one = await booting(ctx);
    const two = await booting(ctx);
    const shared: Begin = { mode: "shared", name: "first-call" };

    expect(await begin(one, shared)).toMatchObject({ told: ["waiting", "loading", "bytes n", "compiling", "starting", "ready"], first: "acme", role: "leader" });
    expect(await begin(two, shared)).toMatchObject({ told: ["waiting", "ready"], first: "acme", role: "follower" });
    await ctx.close();
  }, 300_000);

  // A refusal with everything a page reads off one: a row written with a file
  // nobody uploaded, which says the field and the reason beside its code.
  it("refuses a file nobody uploaded with its code, the field and the reason", async () => {
    const page = await booting();
    expect(await begin(page)).toMatchObject({ first: "acme" });
    const refused = await page.evaluate(async () => {
      const { __app: c, __pderr: pderr } = window as never as BootWin;
      try {
        await c.robot.add({
          tenant: { key: { case: "alias", value: "acme" } },
          alias: "unfiled",
          manual: { name: "manual.txt", body: { case: "ref", value: { digest: `sha256:${"0".repeat(64)}` } } },
        });
        return { code: "served", fields: [], reason: undefined };
      } catch (e) {
        return {
          code: String(e).match(/\[(\w+)\]/)?.[1] ?? String(e),
          fields: pderr.violations(e).map((v) => v.field),
          reason: pderr.reasonOf(e),
        };
      }
    });
    expect(refused).toEqual({ code: "failed_precondition", fields: ["manual.ref.digest"], reason: "FILE_NOT_UPLOADED" });
    await page.close();
  }, 300_000);

  // The two doors of one server, from a tab: what each answers to one Patch,
  // to an Add the schema closes, and to a Patch with no caller; then what the
  // `app` door reads. An answer that did not come is `hung`.
  const doors = (page: Page, alias: string) =>
    page.evaluate(async (alias) => {
      const { __app: c, __dev: dev, __box: box, __pderr: pderr, __client: client, __stint: Stint } = window as never as BootWin;
      const said = (p: Promise<unknown>) =>
        Promise.race([
          p.then(
            () => "served",
            (e: unknown) => `${String(e).match(/\[(\w+)\]/)?.[1] ?? String(e)} ${pderr.reasonOf(e) ?? ""}`.trim(),
          ),
          new Promise<string>((r) => setTimeout(() => r("hung"), 30_000)),
        ]);
      const row = await c.robot.add({ tenant: { key: { case: "alias", value: "acme" } }, alias });
      const ref = { key: { case: "id" as const, value: row.id } };
      const patch = { ref, alias: `${alias}-patched`, dateUpdated: row.dateUpdated! };
      const stint = { tenant: { key: { case: "alias" as const, value: "acme" } }, robotId: row.id, eventId: row.id };
      return {
        nobody: [await said(client(box.transport).robot.patch(patch)), await said(client(box.dev).robot.patch(patch))],
        closed: [await said(c.robot.apply({ ref })), await said(c.robot.patch(patch))],
        schema: [await said(Stint(box.transport).add(stint)), await said(Stint(box.dev).add(stint))],
        dev: await said(dev.robot.patch(patch)),
        reads: (await c.robot.get({ ref })).alias,
      };
    }, alias);
  const answers = (alias: string) => ({
    nobody: ["unauthenticated", "unauthenticated"],
    closed: ["unimplemented METHOD_CLOSED", "unimplemented METHOD_CLOSED"],
    schema: ["unimplemented METHOD_CLOSED", "unimplemented METHOD_CLOSED"],
    dev: "served",
    reads: `${alias}-patched`,
  });

  it("closes the general writes on `box.transport` and serves them on `box.dev`", async () => {
    const page = await booting();
    expect(await begin(page)).toMatchObject({ first: "acme" });
    expect(await doors(page, "door")).toEqual(answers("door"));

    // A door it does not have is refused, and at once: the connection ends.
    expect(await page.evaluate(() => (window as never as BootWin).__knock("nowhere"))).toBe("goodbye");
    await page.close();
  }, 300_000);

  it("has both doors in every tab of a shared sandbox", async () => {
    const ctx = await browser.newContext();
    const [one, two] = [await booting(ctx), await booting(ctx)];
    const shared: Begin = { mode: "shared", name: "doors" };
    expect(await begin(one, shared)).toMatchObject({ role: "leader" });
    expect(await begin(two, shared)).toMatchObject({ role: "follower" });

    expect(await doors(two, "by-two")).toEqual(answers("by-two"));
    expect(await doors(one, "by-one")).toEqual(answers("by-one"));

    // One server: what the second wrote over `dev` is the first's to read.
    const read = await one.evaluate(async () => (await (window as never as BootWin).__app.robot.list({ filters: [] })).items.map((v) => v.alias).sort());
    expect(read).toEqual(["by-one-patched", "by-two-patched"]);
    await ctx.close();
  }, 300_000);

  // Two servers in one document, of different names: what one is told the
  // other never hears of, and starting one's data again leaves the other's.
  it.each(["tab", "shared"] as const)("runs two servers in one page, apart, in %s mode", async (mode) => {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();
    await page.goto(`${origin}/two.html?mode=${mode}`, { waitUntil: "load" });
    await page.waitForFunction(
      () => (window as never as TwoWin).__ready === true || (window as never as TwoWin).__failed !== undefined,
      null,
      { timeout: 240_000 },
    );
    expect(await page.evaluate(() => (window as never as TwoWin).__failed)).toBeUndefined();

    const now = () =>
      page.evaluate(async () => {
        const { __one: one, __two: two } = window as never as TwoWin;
        return {
          one: await one.robots(),
          two: await two.robots(),
          roles: [one.box.state.role, two.box.state.role],
          generation: two.box.state.generation,
        };
      });

    await page.evaluate(async () => {
      const { __one: one, __two: two } = window as never as TwoWin;
      await Promise.all([one.add("only-one"), two.add("only-two")]);
    });
    const before = await now();
    const role = mode === "tab" ? "solo" : "leader";
    expect(before).toMatchObject({ one: ["only-one"], two: ["only-two"], roles: [role, role] });

    await page.evaluate(() => (window as never as TwoWin).__one.box.reset());
    expect(await now()).toEqual({ ...before, one: [] });

    // And one ended is one ended.
    await page.evaluate(() => (window as never as TwoWin).__one.box.close());
    expect(await page.evaluate(() => (window as never as TwoWin).__two.robots())).toEqual(["only-two"]);
    await ctx.close();
  }, 300_000);

  // A tab of `shared.html`, calling as `as`, and how many times it fetched
  // the module: a `GET` of it, which is what loading is -- a tab that only
  // asks whether it changed asks with a `HEAD`.
  const opener =
    (ctx: BrowserContext) =>
    async (as: string): Promise<Tab> => {
      const page = await ctx.newPage();
      let gets = 0;
      const heads: number[] = [];
      page.on("request", (r) => {
        if (r.method() === "GET" && new URL(r.url()).pathname === "/app.wasm")
          gets++;
      });
      page.on("response", (r) => {
        const q = r.request();
        if (q.method() === "HEAD" && new URL(q.url()).pathname === "/app.wasm")
          heads.push(r.status());
      });
      // The server's log lines about its files, which a worker's console
      // hands the page's: how long a new server waited for the last one's
      // hold on the files' store, when it had to.
      const said: string[] = [];
      page.on("console", (m) => {
        if (m.text().includes("sandbox files")) said.push(m.text());
      });
      await page.goto(`${origin}/shared.html?as=${as}`, { waitUntil: "load" });
      await ready(page, as);

      return { page, gets: () => gets, heads: () => heads, said };
    };

  // A tab of `shared.html` that has started, or the test failed with what
  // the page said instead.
  const ready = async (page: Page, as: string) => {
    await page.waitForFunction(
      () => {
        const w = window as never as Win;
        return w.__ready === true || w.__failed !== undefined;
      },
      null,
      { timeout: 240_000 },
    );
    expect(
      await page.evaluate(() => (window as never as Win).__failed),
      as,
    ).toBeUndefined();
  };

  // The generations' directories the origin's private file system holds for
  // the sandbox `apptest`, read from a tab.
  const generations = (t: Tab) =>
    t.page.evaluate(async () => {
      const out: string[] = [];
      try {
        const d = await (
          await (await navigator.storage.getDirectory()).getDirectoryHandle(
            "payday-sandbox",
          )
        ).getDirectoryHandle("apptest");
        for await (const n of (
          d as unknown as { keys(): AsyncIterable<string> }
        ).keys())
          out.push(n);
      } catch {
        // Nothing kept, which is no generation.
      }
      return out.sort();
    });

  // What generation `g`'s directory holds: its own entries (SQLite's journal
  // aside, which comes and goes), the files' store's, the sizes of the files
  // whose bytes it keeps, and the database's size.
  const kept = (t: Tab, g: string | undefined) =>
    t.page.evaluate(async (g) => {
      type D = FileSystemDirectoryHandle & {
        keys(): AsyncIterable<string>;
      };
      const names = async (d: D) => {
        const out: string[] = [];
        for await (const n of d.keys()) out.push(n);
        return out.sort();
      };
      const root = (await navigator.storage.getDirectory()) as D;
      const at = (await (
        await root.getDirectoryHandle("payday-sandbox")
      ).getDirectoryHandle("apptest")).getDirectoryHandle(g ?? "") as Promise<D>;
      const dir = await at;
      const files = (await dir.getDirectoryHandle("files")) as D;
      const data = (await files.getDirectoryHandle("data")) as D;

      const sizes: number[] = [];
      for (const n of await names(data))
        sizes.push((await (await data.getFileHandle(n)).getFile()).size);

      return {
        top: (await names(dir)).filter((v) => !v.endsWith("-journal")),
        store: await names(files),
        data: sizes.sort((a, b) => a - b),
        db: (await (await dir.getFileHandle("sandbox.db")).getFile()).size,
      };
    }, g);

  const state = (t: Tab) =>
    t.page.evaluate(() => (window as never as Win).__box.state);

  // The aliases of every robot the tab's caller may see.
  const robots = (t: Tab) =>
    t.page.evaluate(async () =>
      (
        await (window as never as Win).__app.robot.list({ filters: [] })
      ).items.map((v) => v.alias),
    );

  // A robot, written by the tab's caller into the seeded tenant.
  const add = (t: Tab, alias: string) =>
    t.page.evaluate(async (alias) => {
      const c = (window as never as Win).__app;
      const tenant = await c.tenant.get({
        ref: { key: { case: "alias", value: "acme" } },
      });
      const r = await c.robot.add({
        tenant: { key: { case: "id", value: tenant.id } },
        alias,
      });
      return { tenant: Array.from(tenant.id), robot: Array.from(r.id) };
    }, alias);

  // A file of `size` random bytes, uploaded by the tab's caller through the
  // page's `AssetClient`, written on a robot of `alias`: the robot, and the
  // SHA-256 of what was sent.
  const upload = (t: Tab, alias: string, size: number) =>
    t.page.evaluate(
      async ({ alias, size }) => {
        const w = window as never as Win;
        const b = new Uint8Array(size);
        for (let i = 0; i < b.length; i += 65536)
          crypto.getRandomValues(b.subarray(i, i + 65536));
        const tenant = await w.__app.tenant.get({
          ref: { key: { case: "alias", value: "acme" } },
        });
        const manual = await w.__files.upload(
          new File([b], `${alias}.bin`, { type: "application/x-test" }),
        );
        const r = await w.__app.robot.add({
          tenant: { key: { case: "id", value: tenant.id } },
          alias,
          manual,
        });
        const hex = Array.from(
          new Uint8Array(await crypto.subtle.digest("SHA-256", b)),
          (v) => v.toString(16).padStart(2, "0"),
        ).join("");
        return { robot: Array.from(r.id), sent: hex };
      },
      { alias, size },
    );

  // The SHA-256 of the file a robot holds, read by the tab's caller and
  // downloaded through the page's `AssetClient` -- or the code it was
  // refused with. The file is kept on the window, for a later download of it
  // after the robot is gone.
  const download = (t: Tab, robot: number[]) =>
    t.page.evaluate(async (robot) => {
      const w = window as never as Win;
      try {
        const m = (
          await w.__app.robot.get({
            ref: { key: { case: "id", value: new Uint8Array(robot) } },
          })
        ).manual;
        w.__kept = m;
        const b = await (await w.__files.download(m!)).arrayBuffer();
        return Array.from(
          new Uint8Array(await crypto.subtle.digest("SHA-256", b)),
          (v) => v.toString(16).padStart(2, "0"),
        ).join("");
      } catch (e) {
        return w.__code(e);
      }
    }, robot);

  // `shared`: two tabs of one origin, two people on one server. Everything
  // here is a thing only a browser decides -- whether Web Locks elect one tab,
  // whether a `BroadcastChannel` carries the frames, whether closing a tab
  // lets its lock go -- and the unit tests in the package fake all three.
  it("is one server for every tab, when it is asked to be", async () => {
    const ctx = await browser.newContext();
    const open = opener(ctx);

    const admin = await open("admin");
    const op = await open("op-000");

    // One leader, and only it loaded the module.
    expect(await state(admin)).toMatchObject({
      role: "leader",
      connected: true,
    });
    expect(await state(op)).toMatchObject({
      role: "follower",
      connected: true,
    });
    expect((await state(op)).generation).toBe((await state(admin)).generation);
    expect(admin.gets()).toBe(1);
    expect(op.gets()).toBe(0);

    // And only it runs a server, so only it opens the files' store, which is
    // one opener's at a time: the follower's tab has no worker at all.
    expect(op.page.workers()).toHaveLength(0);
    expect(admin.page.workers().length).toBeGreaterThan(0);

    // The tab that arrived asked whether the leader's build is still the one
    // served -- a `HEAD`, no body -- and, it being so, nobody stepped down.
    await expect.poll(() => op.heads().length, { timeout: 30_000 }).toBe(1);
    expect([200, 304]).toContain(op.heads()[0]);
    expect(await state(admin)).toMatchObject({
      role: "leader",
      connected: true,
    });

    // A write in one tab is a row in the other.
    const written = await admin.page.evaluate(async () => {
      const c = (window as never as Win).__app;
      const t = await c.tenant.get({
        ref: { key: { case: "alias", value: "acme" } },
      });
      const r = await c.robot.add({
        tenant: { key: { case: "id", value: t.id } },
        alias: "shared-a",
      });
      return { tenant: Array.from(t.id), robot: Array.from(r.id) };
    });
    expect(
      await op.page.evaluate(
        async (id) =>
          (
            await (window as never as Win).__app.robot.get({
              ref: { key: { case: "id", value: new Uint8Array(id) } },
            })
          ).alias,
        written.robot,
      ),
    ).toBe("shared-a");

    // Each tab calls as itself. The follower's write is on the trail as the
    // follower's holder, read there by the leader's -- so the server took the
    // header each call carried through the relay, and not one of the tab
    // that runs it.
    const byOp = await op.page.evaluate(async (tenant) => {
      const r = await (window as never as Win).__app.robot.add({
        tenant: { key: { case: "id", value: new Uint8Array(tenant) } },
        alias: "shared-b",
      });
      return Array.from(r.id);
    }, written.tenant);
    const trail = await admin.page.evaluate(
      async ({ tenant, robot }) => {
        const c = (window as never as Win).__app;
        const holder = async (alias: string) => {
          const h = await c.holder.get({
            ref: {
              key: {
                case: "slug",
                value: {
                  alias,
                  tenant: { key: { case: "id", value: new Uint8Array(tenant) } },
                },
              },
            },
          });
          return Array.from(h.id).join(",");
        };
        const audits = await c.audit.list({
          filters: [{ objectId: new Uint8Array(robot) }],
        });
        return {
          actors: audits.items.map((v) => Array.from(v.actorId).join(",")),
          op: await holder("op-000"),
          admin: await holder("admin"),
        };
      },
      { tenant: written.tenant, robot: byOp },
    );
    expect(trail.actors.length).toBeGreaterThan(0);
    expect(trail.actors.every((v) => v === trail.op)).toBe(true);
    expect(trail.op).not.toBe(trail.admin);

    // A file from the follower: through the relay to the server the leader
    // runs, admitted as the follower's caller, claimed by a row -- and the
    // same bytes come back to the follower and to the leader.
    const fromOp = await upload(op, "shared-file", 3 << 20);
    expect(await download(op, fromOp.robot)).toBe(fromOp.sent);
    expect(await download(admin, fromOp.robot)).toBe(fromOp.sent);

    // Held to the server's limit from a follower too, as over HTTP.
    expect(
      await op.page.evaluate(async () => {
        const w = window as never as Win;
        try {
          await w.__files.upload(new Uint8Array((64 << 20) + 1));
          return "uploaded";
        } catch (e) {
          return w.__code(e);
        }
      }),
    ).toBe("resource_exhausted");

    // And somebody the wall does not know is refused, in a follower, while
    // the leader's caller is served by the same server -- a call, and a file
    // either way.
    const nobody = await open("nobody");
    expect(
      await nobody.page.evaluate(async () => {
        const w = window as never as Win;
        try {
          await w.__app.robot.list({ filters: [] });
          return "served";
        } catch (e) {
          return w.__code(e);
        }
      }),
    ).toBe("unauthenticated");
    expect(
      await nobody.page.evaluate(async () => {
        const w = window as never as Win;
        try {
          await w.__files.upload(new Uint8Array([1, 2, 3]));
          return "uploaded";
        } catch (e) {
          return w.__code(e);
        }
      }),
    ).toBe("unauthenticated");
    expect(await download(nobody, fromOp.robot)).toBe("unauthenticated");

    // Closing a follower leaves the leader working.
    await nobody.page.close();
    expect(
      await admin.page.evaluate(
        async () =>
          (await (window as never as Win).__app.robot.list({ filters: [] }))
            .items.length,
      ),
    ).toBeGreaterThan(0);

    // Closing the leader: the other tab's stream in flight ends unavailable,
    // it takes over -- disconnected, then connected as the leader -- and it
    // is a new server on the same database: the same generation, and the
    // rows written before are there. A disconnection, and nothing lost.
    const was = (await state(op)).generation;
    await op.page.evaluate(async (id) => {
      const w = window as never as Win;
      const it = w.__app.robot
        .watch({
          filters: [{ ref: { key: { case: "id", value: new Uint8Array(id) } } }],
        })
        [Symbol.asyncIterator]();
      await it.next();
      w.__ended = it.next().then(
        () => "unexpected message",
        (e: unknown) => w.__code(e),
      );
    }, written.robot);

    // And an upload in flight, which holds its second chunk until the
    // leader is gone: it ends unavailable too, and is not sent again.
    await op.page.evaluate(async () => {
      const w = window as never as Win;
      let reached!: () => void;
      const half = new Promise<void>((r) => {
        reached = r;
      });
      type Gated = {
        size: number;
        type: string;
        slice(s?: number, e?: number, t?: string): Gated;
        arrayBuffer(): Promise<ArrayBuffer>;
      };
      const gated = (b: Blob, at: number): Gated => ({
        size: b.size,
        type: b.type,
        slice: (s = 0, e, t) => gated(b.slice(s, e, t), at + s),
        arrayBuffer: async () => {
          if (at >= 65536 && b.size <= 65536) {
            reached();
            await new Promise(() => {});
          }
          return b.arrayBuffer();
        },
      });
      w.__upEnded = w.__files
        .upload(gated(new Blob([new Uint8Array(1 << 20).fill(7)]), 0))
        .then(
          () => "uploaded",
          (e: unknown) => w.__code(e),
        );
      await half;
    });

    await admin.page.close();

    expect(await op.page.evaluate(() => (window as never as Win).__ended)).toBe(
      "unavailable",
    );
    expect(
      await op.page.evaluate(() => (window as never as Win).__upEnded),
    ).toBe("unavailable");
    await op.page.waitForFunction(
      () => {
        const s = (window as never as Win).__box.state;
        return s.role === "leader" && s.connected;
      },
      null,
      { timeout: 240_000 },
    );

    const states = await op.page.evaluate(
      () => (window as never as Win).__states,
    );
    expect(states.findIndex((s) => !s.connected), JSON.stringify(states)).toBeGreaterThan(0);
    expect(states.at(-1)).toMatchObject({ role: "leader", connected: true });
    expect(states.at(-1)?.generation).toBe(was);
    expect(op.gets()).toBe(1);

    expect(await robots(op)).toEqual(
      expect.arrayContaining(["shared-a", "shared-b", "shared-file"]),
    );
    expect(await download(op, fromOp.robot)).toBe(fromOp.sent);

    // Whether the new server had to wait for the last one's hold on the
    // files' store: a line only when it did. Said rather than asserted, since
    // how long the browser takes to let go is its own.
    console.log(`takeover, the files' store: ${op.said.join(" | ") || "taken at once"}`);

    await ctx.close();
  }, 600_000);

  // What `shared` keeps: a database in the origin's private file system,
  // under a directory per generation. Everything here is a browser's to
  // decide -- whether OPFS keeps a file the Go program's SQLite wrote from a
  // worker inside a worker, whether it opens again from another one, whether
  // the module's validator moves when the file does -- and the unit tests
  // fake all of it.
  it("keeps what was written until it is reset, or the module is rebuilt", async () => {
    const ctx = await browser.newContext();
    const open = opener(ctx);

    const admin = await open("admin");
    const first = (await state(admin)).generation;
    expect(await robots(admin)).not.toContain("kept");
    await add(admin, "kept");

    // A file, which is kept beside its row, in the generation's directory:
    // the claim that writes the bytes runs inside the call that holds the
    // page's one connection to its database, and the bytes go to the files'
    // store rather than to that connection.
    const filed = await admin.page.evaluate(async () => {
      const { __app: c, __embed: embed } = window as never as Win;
      const t = await c.tenant.get({
        ref: { key: { case: "alias", value: "acme" } },
      });
      const r = await c.robot.add({
        tenant: { key: { case: "id", value: t.id } },
        alias: "kept-filed",
        manual: await embed(
          new File(["how to keep a robot"], "manual.txt", {
            type: "text/plain",
          }),
        ),
      });
      const m = (await c.robot.get({ ref: { key: { case: "id", value: r.id } } }))
        .manual;
      return `${m?.body.case} ${m?.name} ${m?.body.case === "ref" ? m.body.value.size : 0}`;
    });
    expect(filed).toBe("ref manual.txt 19");

    // And one of a few megabytes, uploaded through the page's `AssetClient`.
    const uploaded = await upload(admin, "kept-uploaded", 3 << 20);

    // The page reloaded: a new worker, a new server, on the same generation,
    // and the row and the bytes are there -- which is the files' store opened
    // again on the directory the last worker held until it was ended.
    await admin.page.reload({ waitUntil: "load" });
    await ready(admin.page, "admin, reloaded");
    expect(await state(admin)).toMatchObject({
      role: "leader",
      connected: true,
      generation: first,
    });
    expect(await robots(admin)).toEqual(
      expect.arrayContaining(["kept", "kept-filed", "kept-uploaded"]),
    );
    expect(await download(admin, uploaded.robot)).toBe(uploaded.sent);
    console.log(`reload, the files' store: ${admin.said.join(" | ") || "taken at once"}`);

    // Every page closed, and one opened again: the row is there, on the
    // same generation, and only the new tab loaded the module.
    await admin.page.close();
    const back = await open("admin");
    expect(await state(back)).toMatchObject({
      role: "leader",
      connected: true,
      generation: first,
    });
    expect(await robots(back)).toEqual(
      expect.arrayContaining(["kept", "kept-filed", "kept-uploaded"]),
    );
    expect(await download(back, uploaded.robot)).toBe(uploaded.sent);

    // What is in the origin's private file system: one generation's
    // directory, with the database in it and the files' store beside it --
    // the two files' bytes, each in a file of its own, and a database
    // smaller than the larger of them, which holds neither. What is inside the
    // generation's directory is the server's own, so that half is asked of the
    // stock one.
    expect(await generations(back)).toEqual([first]);
    if (stock) {
      expect(await kept(back, first)).toEqual({
        top: ["files", "sandbox.db"],
        store: ["LOCK", "blob", "data", "refs"],
        data: [19, 3 << 20],
        db: expect.any(Number),
      });
      // The seed alone is a megabyte or so; the 3 MiB upload in it would be
      // more than the upload.
      expect((await kept(back, first)).db).toBeLessThan(3 << 20);
    }

    // Reset from a follower: every tab sees the first rows and a new
    // generation, and the old one's directory is gone, files and all.
    const follower = await open("op-000");
    expect(await state(follower)).toMatchObject({ role: "follower" });

    // Which has no server of its own, and so never opens the files' store:
    // no worker in it, while the leader's tab has one.
    expect(follower.page.workers()).toHaveLength(0);
    expect(back.page.workers().length).toBeGreaterThan(0);

    await follower.page.evaluate(() => (window as never as Win).__box.reset());
    const second = (await state(follower)).generation;
    expect(second).not.toBe(first);
    expect(await state(follower)).toMatchObject({ connected: true });
    await back.page.waitForFunction(
      (g) => {
        const s = (window as never as Win).__box.state;
        return s.connected && s.generation === g;
      },
      second,
      { timeout: 60_000 },
    );
    // The first state is the seed's: its holders are there to call as --
    // a list answers rather than refusing who is calling -- and it has no
    // robot.
    expect(await robots(back)).toEqual([]);
    expect(await robots(follower)).toEqual([]);

    // And the file went with the data: the one `back` downloaded before is
    // not there to download from the new generation.
    expect(
      await back.page.evaluate(async () => {
        const w = window as never as Win;
        try {
          await w.__files.download(w.__kept!);
          return "downloaded";
        } catch (e) {
          return w.__code(e);
        }
      }),
    ).toBe("not_found");

    // Read off the file system rather than inferred from the answer above:
    // the reset removed the old generation's directory with the files' store
    // in it, the moment after it ended the server that held that store.
    expect(await generations(back)).toEqual([second]);
    expect(
      await back.page.evaluate(async () => {
        const out: string[] = [];
        for await (const n of (
          (await navigator.storage.getDirectory()) as unknown as {
            keys(): AsyncIterable<string>;
          }
        ).keys())
          out.push(n);
        return out;
      }),
    ).toEqual(["payday-sandbox"]);
    if (stock) {
      expect(await kept(back, second)).toEqual({
        top: ["files", "sandbox.db"],
        store: ["LOCK", "blob", "data", "refs"],
        data: [],
        db: expect.any(Number),
      });
    }

    // A rebuilt module: the same bytes under another validator, which is
    // what a build that changed an entity looks like to the page. Vite's
    // `ETag` for a file in `public/` is made of its size and mtime, so moving
    // the mtime is enough -- read off the header rather than assumed.
    await add(back, "before-the-build");
    await back.page.close();
    await follower.page.close();

    const etag = async () =>
      (await fetch(`${origin}/app.wasm`, { method: "HEAD" })).headers.get("etag");
    const was = await etag();
    const later = new Date(Date.now() + 60_000);
    await utimes(join(dir, "app.wasm"), later, later);
    expect(await etag()).not.toBe(was);

    const rebuilt = await open("admin");
    const third = (await state(rebuilt)).generation;
    expect(third).not.toBe(second);
    expect(await robots(rebuilt)).not.toContain("before-the-build");
    expect(rebuilt.gets()).toBe(1);

    await ctx.close();
  }, 600_000);

  // `ui.html`: the app as an app wires the sandbox's own UI, the loading
  // screen around it and the overlay inside, from
  // `@lesomnus/payday/react/sandbox`. What is asserted is what the page
  // draws, read off the page as somebody would read it.
  const ui = async (ctx: BrowserContext, query = ""): Promise<Page> => {
    const page = await ctx.newPage();
    await page.goto(`${origin}/ui.html${query}`, { waitUntil: "load" });
    return page;
  };

  // The app is up: the screen handed over and the list of robots answered.
  const shown = (page: Page) =>
    page.waitForFunction(
      () => {
        const t = document.getElementById("robots")?.textContent;
        return t !== undefined && t !== "…";
      },
      null,
      { timeout: 240_000 },
    );
  const seen = (page: Page) =>
    page.evaluate(() => (window as never as UiWin).__seen);
  const listed = (page: Page) =>
    page.evaluate(async () =>
      (await (window as never as UiWin).__app.robot.list({ filters: [] })).items.map((v) => v.alias),
    );

  // A detail page's row, once it has answered.
  const holder = async (page: Page) => {
    await page.waitForFunction(
      () => {
        const t = document.getElementById("holder")?.textContent;
        return t !== undefined && t !== "…";
      },
      null,
      { timeout: 240_000 },
    );
    return page.locator("#holder").textContent();
  };
  // Every holder, read a page at a time to the end: the ids in order, and
  // the id of each alias.
  const holders = (page: Page) =>
    page.evaluate(async () => {
      const { __app: c, __idOf: idOf } = window as never as UiWin;
      const ids: string[] = [];
      const byAlias: Record<string, string> = {};
      let after = "";
      do {
        const r = await c.holder.list({ filters: [], size: 100, after });
        for (const v of r.items) {
          ids.push(idOf(v.id));
          byAlias[v.alias] = idOf(v.id);
        }
        after = r.next;
      } while (after !== "");
      return { ids: ids.sort(), byAlias };
    });

  // At loopback speed the last byte can arrive before React paints the
  // first count. Limit transfer speed only in tests observing that paint.
  const downloading = async (ctx: BrowserContext, query = "") => {
    const page = await ctx.newPage();
    const cdp = await ctx.newCDPSession(page);
    await cdp.send("Network.emulateNetworkConditions", { offline: false, latency: 0, downloadThroughput: 50e6, uploadThroughput: -1 });
    await page.goto(`${origin}/ui.html${query}`, { waitUntil: "load" });
    return page;
  };

  it("draws a first visit as a download and a reload as the last visit's module", async () => {
    const ctx = await browser.newContext();
    const page = await downloading(ctx);
    await shown(page);
    const first = await seen(page);
    expect(first).toContain("Downloading the app");
    expect(first).toContain("Starting the server");
    expect(first).not.toContain("Reading the app kept from your last visit");

    await page.reload({ waitUntil: "load" });
    await shown(page);
    const again = await seen(page);
    expect(again).toContain("Reading the app kept from your last visit");
    expect(again).not.toContain("Downloading the app");
    await ctx.close();
  }, 300_000);

  it("reaches the app when the module's length is not knowable", async () => {
    const ctx = await browser.newContext();
    for (const url of ["/encoded/app.wasm", "/chunked/app.wasm"]) {
      const page = await downloading(ctx, `?url=${url}`);
      await shown(page);
      expect(await page.evaluate(() => (window as never as UiWin).__read), url).toBe(true);
      await page.close();
    }
    await ctx.close();
  }, 300_000);

  it("shows why a start failed, and Retry starts it in the same page", async () => {
    const ctx = await browser.newContext();
    const page = await ui(ctx, stock ? "?fail=1" : "?fail=ready");
    const alert = page.getByRole("alert");
    await alert.waitFor({ timeout: 240_000 });
    if (stock) expect(await alert.textContent()).toMatch(/Unexpected token '<'|GET \/nowhere\/wasm_exec\.js failed/);
    expect(await page.getByRole("status").textContent()).toBe("The sandbox did not start");

    await page.addStyleTag({ content: `
      body { letter-spacing: 24px !important }
      button, [data-payday], [role="status"] { display: none !important }
    ` });
    expect(await page.evaluate(() => document.querySelector('[role="status"]') === null)).toBe(true);
    const status = page.getByRole("status");
    expect(await status.isVisible()).toBe(true);
    expect(await status.evaluate(e => getComputedStyle(e).letterSpacing)).not.toBe("24px");
    const before = page.url();
    await page.getByRole("button", { name: "Retry" }).click();
    await shown(page);
    expect(page.url()).toBe(before);
    await ctx.close();
  }, 300_000);

  it("resets every tab when one confirms, and none when it cancels", async () => {
    const ctx = await browser.newContext();
    const q = "?mode=shared&name=ui-reset";
    const one = await ui(ctx, q);
    await shown(one);
    const two = await ui(ctx, q);
    await shown(two);

    await one.evaluate(async () => {
      const c = (window as never as UiWin).__app;
      const tenant = await c.tenant.get({ ref: { key: { case: "alias", value: "acme" } } });
      await c.robot.add({ tenant: { key: { case: "id", value: tenant.id } }, alias: "kept-1" });
    });
    expect(await listed(two)).toContain("kept-1");

    // From the second tab, which does not run the server.
    expect(await two.evaluate(() => (window as never as UiWin).__box.state.role)).toBe("follower");
    await two.getByRole("button", { name: "Sandbox", exact: true }).click();
    await two.getByRole("button", { name: "Reset sandbox" }).click();
    const dialog = two.getByRole("dialog", { name: "Reset the sandbox?" });
    expect(await dialog.textContent()).toContain("for every tab of this site that shares this sandbox");
    await two.getByRole("button", { name: "Cancel" }).click();
    await dialog.waitFor({ state: "detached" });

    expect(await listed(one)).toContain("kept-1");
    expect(await listed(two)).toContain("kept-1");
    for (const t of [one, two]) expect(await t.evaluate(() => (window as never as UiWin).__generations)).toEqual([]);

    await two.getByRole("button", { name: "Reset sandbox" }).click();
    await two.getByRole("button", { name: "Reset", exact: true }).click();

    // Both tabs: a new generation, and the list each draws read again from it.
    for (const t of [one, two]) {
      await t.waitForFunction(() => (window as never as UiWin).__generations.length === 1, null, { timeout: 120_000 });
      await t.waitForFunction(
        () => {
          const v = document.getElementById("robots")?.textContent;
          return v !== undefined && v !== "…" && !v.includes("kept-1");
        },
        null,
        { timeout: 120_000 },
      );
      expect(await listed(t)).not.toContain("kept-1");
    }
    await ctx.close();
  }, 600_000);

  // What a shared sandbox is for, on a page: a detail page is a URL, and a
  // reload comes back to it -- the same id, the same row -- because the
  // database is kept and the seed went into it once. The generation is the
  // proof of that and the count is the check: this app's seed is a fixed
  // script, so a seed run again on a new generation is the same rows under
  // the same ids, and only `state.generation` tells it apart; one run again
  // into the kept database would be twice the rows, or a start that failed
  // on the first alias.
  //
  // And the other half of a path to a row: a row written in the session is
  // gone after a reset, so a page on its detail leaves for its root, and a
  // page that arrives at the old URL cold is told `not found`.
  it("opens the same row by its id after a reload when shared, and seeds once", async () => {
    const ctx = await browser.newContext();
    const q = "?mode=shared&name=ui-detail";
    const page = await ui(ctx, q);
    await shown(page);

    const seeded = await holders(page);
    // The seed: `admin`, and `op-000` to `op-199`.
    expect(seeded.ids).toHaveLength(201);
    const id = seeded.byAlias["op-042"]!;
    expect(id).toBeDefined();
    const generation = await page.evaluate(() => (window as never as UiWin).__box.state.generation);

    const written = await page.evaluate(async () => {
      const { __app: c, __idOf: idOf } = window as never as UiWin;
      const t = await c.tenant.get({ ref: { key: { case: "alias", value: "acme" } } });
      const h = await c.holder.add({ tenant: { key: { case: "id", value: t.id } }, alias: "written" });
      return idOf(h.id);
    });
    const before = await holders(page);
    expect(before.ids).toHaveLength(202);

    const detail = (v: string) => `${origin}/ui.html${q}&holder=${encodeURIComponent(v)}`;
    await page.goto(detail(id), { waitUntil: "load" });
    expect(await holder(page)).toBe("op-042");

    await page.reload({ waitUntil: "load" });
    expect(await holder(page)).toBe("op-042");
    expect(page.url()).toBe(detail(id));
    expect(await page.evaluate(() => (window as never as UiWin).__box.state.generation)).toBe(generation);

    const after = await holders(page);
    expect(after.ids).toEqual(before.ids);
    expect(after.byAlias).toEqual(before.byAlias);

    // Reset from the detail page of the written row: the page goes to its
    // root, on the new generation, and draws the list from it.
    await page.goto(detail(written), { waitUntil: "load" });
    expect(await holder(page)).toBe("written");
    await page.getByRole("button", { name: "Sandbox", exact: true }).click();
    await page.getByRole("button", { name: "Reset sandbox" }).click();
    await page.getByRole("button", { name: "Reset", exact: true }).click();
    await page.waitForURL((u) => !u.searchParams.has("holder"), { timeout: 120_000 });
    expect(page.url()).toBe(`${origin}/ui.html${q}`);
    await shown(page);
    expect(await page.evaluate(() => (window as never as UiWin).__box.state.generation)).not.toBe(generation);
    const again = await holders(page);
    expect(again.ids).toEqual(seeded.ids);
    expect(again.byAlias["written"]).toBeUndefined();

    // The old URL, opened cold: a row this generation does not have.
    await page.goto(detail(written), { waitUntil: "load" });
    expect(await holder(page)).toBe("not found");
    expect(page.url()).toBe(detail(written));
    await ctx.close();
  }, 600_000);

  it("keeps Monaco laid out inside Devtools under a page-wide reset", async () => {
    const page = await browser.newPage();
    try {
      await page.goto(`${origin}/devtools.html`);
      await page.addStyleTag({ content: "button, select, .view-line { display: none !important }" });
      await page.getByText("payday", { exact: true }).click({ timeout: 240_000 });
      const entity = page.getByRole("combobox", { name: "entity" });
      await entity.click();
      await entity.fill("robot");
      await page.getByRole("option", { name: "app.Robot", exact: true }).click();
      await entity.click();
      await page.getByRole("option", { name: "app.Robot", exact: true, selected: true }).waitFor();
      await entity.press("Escape");
      const rows = page.getByLabel("served", { exact: true });
      await rows.getByText("arm-01", { exact: true }).first().waitFor();
      await rows.locator("tbody tr").first().getByRole("button").first().click();
      // Monaco replaces its line nodes while measuring the first layout.
      await page.waitForFunction(() => {
        const root = document.querySelector('[data-payday="devtools"]')?.shadowRoot;
        const line = root?.querySelector(".monaco-editor .view-line");
        return line && getComputedStyle(line).position === "absolute" && line.clientHeight > 0;
      });
    } finally {
      await page.close();
    }
  }, 300_000);

  it("opens and closes the overlay without moving the app", async () => {
    const ctx = await browser.newContext();
    const page = await ui(ctx);
    const asked: string[] = [];
    page.on("request", (r) => asked.push(r.url()));
    await page.reload({ waitUntil: "load" });
    await shown(page);
    await page.addStyleTag({ content: "button, [role=dialog] { display: none !important }" });
    const app = page.locator("#app");
    const at = await app.boundingBox();

    const toggle = page.getByRole("button", { name: "Sandbox", exact: true });
    await toggle.click();
    await page.getByRole("region", { name: "Sandbox" }).waitFor();
    expect(await app.boundingBox()).toEqual(at);

    await page.getByRole("button", { name: "Reset sandbox" }).click();
    await page.getByRole("dialog").waitFor();
    expect(await app.boundingBox()).toEqual(at);

    // Escape in the dialog is its Cancel, and in the panel closes it.
    await page.keyboard.press("Escape");
    await page.getByRole("dialog").waitFor({ state: "detached" });
    expect(await page.getByRole("region", { name: "Sandbox" }).count()).toBe(1);
    expect(await page.evaluate(() => document.activeElement?.shadowRoot?.activeElement?.textContent)).toBe("Reset sandbox");
    expect(await app.boundingBox()).toEqual(at);

    await page.keyboard.press("Escape");
    await page.getByRole("region", { name: "Sandbox" }).waitFor({ state: "detached" });
    expect(await page.evaluate(() => document.activeElement?.shadowRoot?.activeElement?.textContent)).toBe("Sandbox");
    expect(await app.boundingBox()).toEqual(at);

    // The control for the page below: the sandbox's UI was fetched here.
    expect(asked.some((u) => u.includes("react/sandbox"))).toBe(true);
    await ctx.close();
  }, 300_000);

  it("is not in a page against a real server, not even as a download", async () => {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();
    const asked: string[] = [];
    page.on("request", (r) => asked.push(r.url()));
    await page.goto(`${origin}/ui.html?real=1`, { waitUntil: "load" });
    await page.getByText("real server").waitFor();

    expect(await page.getByRole("button", { name: "Sandbox" }).count()).toBe(0);
    expect(await page.locator('[role="dialog"], [aria-controls]').count()).toBe(0);
    expect(asked.filter((u) => u.includes("react/sandbox") || u.includes("app.wasm"))).toEqual([]);
    await ctx.close();
  }, 120_000);
});

// lengthless serves the module the two ways a page cannot count to the end of:
// `/encoded/app.wasm` as brotli with `content-encoding: br`, which is what a
// static host negotiates for the `.br` the template's build writes, and
// `/chunked/app.wasm` with no `content-length` at all. Over real HTTP, so the
// browser decodes the first as it would from a CDN -- a route fulfilled by
// Playwright would not be the same response.
function lengthless(file: string) {
  let encoded: Promise<Buffer> | undefined;
  return {
    name: "pdtest-lengthless",
    configureServer(server: ViteDevServer) {
      server.middlewares.use(async (req, res, next) => {
        const path = (req.url ?? "").split("?")[0];
        if (path !== "/encoded/app.wasm" && path !== "/chunked/app.wasm") return next();
        try {
          res.setHeader("content-type", "application/wasm");
          if (path === "/encoded/app.wasm") {
            // Quality 1: this is about the header, not the ratio, and the
            // template's 9 is seconds on a module this size.
            encoded ??= readFile(file).then((b) =>
              promisify(brotliCompress)(b, { params: { [constants.BROTLI_PARAM_QUALITY]: 1 } }),
            );
            const b = await encoded;
            res.setHeader("content-encoding", "br");
            res.setHeader("content-length", String(b.length));
            res.end(b);
            return;
          }
          // Written in pieces with no length said, which node sends chunked.
          const b = await readFile(file);
          for (let i = 0; i < b.length; i += 1 << 20) res.write(b.subarray(i, i + (1 << 20)));
          res.end();
        } catch (e) {
          next(e);
        }
      });
    },
  };
}

// What `shared.html` leaves on its window, for the test above.
type Win = {
  __ready?: boolean;
  __failed?: string;
  __box: Sandbox;
  __states: State[];
  __app: App;
  __code: (e: unknown) => string;
  __ended?: Promise<string>;
  __embed: (f: File) => Promise<never>;
  __files: AssetClient;
  __kept?: Asset | undefined;
  __upEnded?: Promise<string>;
};

// What a test asks of `boot.html`'s start: what differs of the server goes in
// `server`, since `start` refuses it beside one.
type Begin = Pick<Opts, "cache" | "mode" | "name" | "readyTimeoutMs"> & {
  server?: Partial<Server>;
  abortOn?: Boot["step"];
};

// What `boot.html` leaves on its window.
type BootWin = {
  __ready?: boolean;
  __box: Sandbox;
  __app: App;
  // The same client over `box.dev`, a client over any transport calling as
  // nobody, and one of the entity whose Add the schema closes, as the admin.
  __dev: App;
  __client: (t: Transport) => App;
  __stint: (t: Transport) => Client<typeof StintService>;
  // What the server answers on a port handed to it for a door by that name.
  __knock(door: string): Promise<"goodbye" | "a message" | "nothing">;
  __pderr: typeof import("@lesomnus/payday/pderr");
  __start(o: Begin): Promise<{ told: string[]; failed?: string; first?: string; role?: string }>;
};

// What `two.html` leaves on its window: each server, as it is asked.
type TwoWin = { __ready?: boolean; __failed?: string; __one: Two; __two: Two };
type Two = { box: Sandbox; add(alias: string): Promise<void>; robots(): Promise<string[]> };

// What `ui.html` leaves on its window.
type UiWin = {
  __idOf: (b: Uint8Array) => string;
  __seen: string[];
  __read: boolean;
  __app: App;
  __box: Sandbox;
  __generations: string[];
};

type Tab = {
  page: Page;
  gets: () => number;
  heads: () => number[];
  said: string[];
};
