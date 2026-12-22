// wasm/loader.test.mjs — 通用 JS loader/SDK 的 Node 测试
//
// 运行（仓库根目录，需先构建 wasm 并备好配套胶水）：
//   GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -o wasm/grib.wasm ./wasm
//   cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" wasm/wasm_exec.js
//   node --test wasm/loader.test.mjs
//
// 可用环境变量覆盖输入路径：GRIB_WASM / GRIB_WASM_EXEC。
import test, { before, after } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import fsp from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import zlib from "node:zlib";
import { execFileSync } from "node:child_process";
import { fileURLToPath, pathToFileURL } from "node:url";

import loader from "./loader.js";

const { load, SimpleGribError, toBytes, normalizeResult, scanMessages } = loader;

const here = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(here, "..");
const wasmPath = process.env.GRIB_WASM || path.join(repoRoot, "wasm", "grib.wasm");
const grib2Path = path.join(repoRoot, "testdata", "ecc-xcheck", "poscorners.grib2");
const grib1Path = path.join(repoRoot, "testdata", "step-range", "g1_ecmwf_3h.grib1");
const gh500Path = path.join(repoRoot, "testdata", "gribw-xcheck", "complex_52_gh500_real.grib2");

function resolveGlue() {
  if (process.env.GRIB_WASM_EXEC) return process.env.GRIB_WASM_EXEC;
  let goroot = process.env.GOROOT || "";
  if (!goroot) {
    try {
      goroot = execFileSync("go", ["env", "GOROOT"], { encoding: "utf8" }).trim();
    } catch (_) {
      goroot = "";
    }
  }
  const fromGoroot = goroot && path.join(goroot, "lib", "wasm", "wasm_exec.js");
  if (fromGoroot && fs.existsSync(fromGoroot)) return fromGoroot;
  const local = path.join(repoRoot, "wasm", "wasm_exec.js");
  if (fs.existsSync(local)) return local;
  throw new Error(
    "找不到 wasm_exec.js：请先 cp \"$(go env GOROOT)/lib/wasm/wasm_exec.js\" wasm/ 或设置 GRIB_WASM_EXEC"
  );
}

const gluePath = resolveGlue();

function assertBuilt() {
  if (!fs.existsSync(wasmPath)) {
    throw new Error(
      "找不到 wasm 模块 " +
        wasmPath +
        "：请先 GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -o wasm/grib.wasm ./wasm"
    );
  }
  if (!fs.existsSync(gluePath)) {
    throw new Error("找不到 wasm_exec.js：" + gluePath);
  }
}

let tmpDir;
let sdk;
let grib2;
let grib1;
let wasmBytes;
let glueSource;

before(async () => {
  assertBuilt();
  grib2 = new Uint8Array(await fsp.readFile(grib2Path));
  grib1 = new Uint8Array(await fsp.readFile(grib1Path));
  wasmBytes = new Uint8Array(await fsp.readFile(wasmPath));
  glueSource = await fsp.readFile(gluePath, "utf8");

  // 把 wasm 与胶水放进临时目录：主实例故意不传 glue，验证"从 wasm 同目录推导 wasm_exec.js"。
  tmpDir = await fsp.mkdtemp(path.join(os.tmpdir(), "simple-grib-loader-"));
  await fsp.copyFile(wasmPath, path.join(tmpDir, "grib.wasm"));
  await fsp.copyFile(gluePath, path.join(tmpDir, "wasm_exec.js"));
  sdk = await load({
    wasm: path.join(tmpDir, "grib.wasm"),
    goVersion: "go1", // 只写主版本：按前缀匹配 go1.x
  });
});

after(async () => {
  if (tmpDir) await fsp.rm(tmpDir, { recursive: true, force: true });
});

test("load(): 推导同目录胶水，暴露版本与配套信息", () => {
  assert.match(sdk.version(), /^\d+\.\d+\.\d+$/);
  assert.match(sdk.goVersion(), /^go1\.\d+/);
  const info = sdk.info();
  assert.equal(info.wasmGoVersion, sdk.goVersion());
  assert.ok(info.glueImports >= 10, "glue 导入数异常: " + info.glueImports);
  assert.equal(typeof sdk.raw.decode, "function");
});

test("decode/metadata: 返回 Promise，结果是 TypedArray", async () => {
  const pending = sdk.decode(grib2, { values: true, points: true });
  assert.ok(pending instanceof Promise, "decode 必须返回 Promise");
  const res = await pending;

  assert.equal(res.ok, true);
  assert.equal(res.numMessages, 1);
  const m = res.messages[0];
  assert.equal(m.edition, 2);
  assert.ok(m.values instanceof Float32Array, "GRIB2 values 应为 Float32Array");
  assert.equal(m.values.length, 9);
  assert.ok(m.grid.lats instanceof Float64Array, "lats 应为 Float64Array");
  assert.ok(m.grid.lons instanceof Float64Array, "lons 应为 Float64Array");
  assert.equal(m.grid.lats.length, 3);
  assert.equal(m.stats.count, 9);

  // metadata 默认不解码数值
  const md = await sdk.metadata(grib2);
  assert.equal(md.ok, true);
  assert.equal("values" in md.messages[0], false, "metadata 不应带 values");
  assert.ok(md.messages[0].grid.lats instanceof Float64Array);

  // product 直接带 shortName / paramId（paramdb 概念查询，与 ecCodes 同源）
  assert.equal(md.messages[0].product.shortName, "t");
  assert.equal(md.messages[0].product.paramId, 130);
  // 样本层值缺失：hasValue=false，且不出现 levelValue
  assert.equal(md.messages[0].product.level1.hasValue, false);
  assert.equal("levelValue" in md.messages[0].product.level1, false);
});

test("product: shortName / paramId / levelValue（按参数 + 层次分组用）", async () => {
  // GRIB2 等压面位势高度：gh / 156，100 层 50000 Pa
  const md = await sdk.metadata(gh500Path);
  assert.equal(md.ok, true);
  const p = md.messages[0].product;
  assert.equal(p.shortName, "gh");
  assert.equal(p.paramId, 156);
  assert.equal(p.level1.type, 100);
  assert.equal(p.level1.hasValue, true);
  assert.equal(p.level1.levelValue, 50000);
  assert.equal(p.level1.scale, 50000, "scale 是兼容旧调用方的同值别名");
  assert.match(p.level1.typeName, /Isobaric/i);
  assert.equal(p.level2.hasValue, false);
  assert.equal("levelValue" in p.level2, false, "缺失层值不应出现 levelValue");

  // GRIB1：层值 0 是合法值，必须存在；shortName/paramId 来自 GRIB1 概念链
  const md1 = await sdk.metadata(grib1Path);
  assert.equal(md1.ok, true);
  const p1 = md1.messages[0].product;
  assert.equal(p1.shortName, "tpara");
  assert.equal(p1.paramId, 173228);
  assert.equal(p1.level1.hasValue, true);
  assert.equal(p1.level1.levelValue, 0);
});

test("GRIB1 的 values 是 Float64Array（原生精度）", async () => {
  const res = await sdk.decode(grib1);
  assert.equal(res.ok, true);
  const m = res.messages[0];
  assert.equal(m.edition, 1);
  assert.ok(m.values instanceof Float64Array, "GRIB1 values 应为 Float64Array");
  assert.equal(m.values.length, 40913);
});

test("入参形态：ArrayBuffer / 视图 / DataView / number[] / Blob / Response / 路径 / URL / Promise", async () => {
  const forms = {
    ArrayBuffer: grib2.buffer.slice(0),
    Uint8Array: grib2,
    "带偏移的视图": (() => {
      const padded = new Uint8Array(grib2.length + 10);
      padded.set(grib2, 4);
      return new Uint8Array(padded.buffer, 4, grib2.length);
    })(),
    DataView: new DataView(grib2.buffer, grib2.byteOffset, grib2.byteLength),
    "number[]": Array.from(grib2),
    Blob: new Blob([grib2]),
    Response: new Response(grib2),
    "文件路径": grib2Path,
    "file:// URL": pathToFileURL(grib2Path),
    Promise: Promise.resolve(grib2),
  };
  for (const [name, input] of Object.entries(forms)) {
    const res = await sdk.decode(input);
    assert.equal(res.ok, true, name + " 解码失败: " + JSON.stringify(res.errors));
    assert.ok(res.messages[0].values instanceof Float32Array, name + " values 不是 Float32Array");
  }
});

test("并发调用排队执行，结果按调用顺序落定", async () => {
  const order = [];
  const ps = [
    sdk.decode(grib2).then((r) => (order.push("a"), r)),
    sdk.metadata(grib2).then((r) => (order.push("b"), r)),
    sdk.decode(grib2, { perPoint: true }).then((r) => (order.push("c"), r)),
  ];
  const [ra, rb, rc] = await Promise.all(ps);
  assert.equal(ra.ok && rb.ok && rc.ok, true);
  assert.equal("values" in rb.messages[0], false);
  assert.deepEqual(order, ["a", "b", "c"]);
});

test("wasm 来源形态：ArrayBuffer + glue 源码", async () => {
  const s = await load({
    wasm: wasmBytes.buffer.slice(0),
    glue: { source: glueSource, name: "wasm_exec.js" },
  });
  const res = await s.decode(grib2);
  assert.equal(res.ok, true);
  assert.equal(s.goVersion(), sdk.goVersion());
});

test("wasm 来源形态：gzip+base64 内联载荷（单文件版路径）+ file:// 胶水", async () => {
  const gz = zlib.gzipSync(Buffer.from(wasmBytes));
  const s = await load({
    wasm: { gzipBase64: gz.toString("base64") },
    glue: pathToFileURL(gluePath),
  });
  const res = await s.metadata(grib2);
  assert.equal(res.ok, true);
  assert.equal(res.messages[0].edition, 2);
});

test("wasm 来源形态：Response / Blob", async () => {
  const s1 = await load({ wasm: new Response(wasmBytes), glue: gluePath });
  assert.equal((await s1.metadata(grib2)).ok, true);
  const s2 = await load({ wasm: new Blob([wasmBytes]), glue: gluePath });
  assert.equal((await s2.metadata(grib2)).ok, true);
});

test("glue 与 wasm 不配套：缺导入 → GLUE_MISMATCH（实例化前拦截）", async () => {
  class FakeGo {
    constructor() {
      this.argv = ["js"];
      this.env = {};
      this.importObject = { gojs: {} };
    }
    async run() {}
  }
  await assert.rejects(load({ wasm: wasmPath, glue: FakeGo }), (e) => {
    assert.ok(e instanceof SimpleGribError);
    assert.equal(e.code, "GLUE_MISMATCH");
    assert.ok(e.details.missingImports.length > 0);
    assert.ok(e.details.missingImports.some((s) => s.startsWith("gojs.")));
    assert.match(e.message, /wasm_exec\.js/);
    assert.match(e.message, /不配套/);
    return true;
  });
});

test("glue 缺失 / 非法 / 不是 Go 类", async () => {
  await assert.rejects(load({ wasm: wasmPath, glue: {} }), (e) => e.code === "GLUE_MISSING");
  await assert.rejects(load({ wasm: wasmPath, glue: 42 }), (e) => e.code === "GLUE_MISSING");
  await assert.rejects(
    load({ wasm: wasmPath, glue: class {} }),
    (e) => e.code === "GLUE_INVALID"
  );
  await assert.rejects(
    load({ wasm: wasmPath, glue: { source: "/* 不挂 globalThis.Go */" } }),
    (e) => e.code === "GLUE_LOAD_FAILED"
  );
});

test("非法 wasm / 缺失文件", async () => {
  await assert.rejects(
    load({ wasm: new Uint8Array([1, 2, 3, 4]), glue: gluePath }),
    (e) => e.code === "WASM_INVALID"
  );
  await assert.rejects(
    load({ wasm: path.join(tmpDir, "missing.wasm"), glue: gluePath }),
    (e) => e.code === "LOAD_FAILED"
  );
});

test("goVersion 断言：不匹配 → GO_VERSION_MISMATCH", async () => {
  await assert.rejects(
    load({ wasm: wasmPath, glue: gluePath, goVersion: "go0.0.0" }),
    (e) => {
      assert.ok(e instanceof SimpleGribError);
      assert.equal(e.code, "GO_VERSION_MISMATCH");
      assert.equal(e.details.expected, "go0.0.0");
      assert.equal(e.details.actual, sdk.goVersion());
      assert.match(e.message, /wasm 由 go1\./);
      return true;
    }
  );
});

test("业务失败不 reject：坏字节返回 {ok:false, errors}", async () => {
  const res = await sdk.decode(new Uint8Array([1, 2, 3, 4]));
  assert.equal(res.ok, false);
  assert.ok(Array.isArray(res.errors) && res.errors.length > 0);
});

test("入参错误 → BAD_INPUT / LOAD_FAILED", async () => {
  await assert.rejects(sdk.decode(123), (e) => e.code === "BAD_INPUT");
  await assert.rejects(sdk.decode(null), (e) => e.code === "BAD_INPUT");
  await assert.rejects(sdk.decode([0, 256]), (e) => e.code === "BAD_INPUT");
  await assert.rejects(sdk.decode({}), (e) => e.code === "BAD_INPUT");
  await assert.rejects(
    sdk.decode(path.join(tmpDir, "nope.grib2")),
    (e) => e.code === "LOAD_FAILED"
  );
});

test("scanMessages: 纯 JS 扫描单条 / 拼接 / 视图入参", () => {
  assert.deepEqual(scanMessages(grib2), [{ offset: 0, size: grib2.length, edition: 2 }]);
  assert.deepEqual(scanMessages(grib1), [{ offset: 0, size: grib1.length, edition: 1 }]);

  const multi = new Uint8Array(grib1.length + grib2.length + grib1.length);
  multi.set(grib1, 0);
  multi.set(grib2, grib1.length);
  multi.set(grib1, grib1.length + grib2.length);
  const scanned = scanMessages(multi);
  assert.deepEqual(scanned, [
    { offset: 0, size: grib1.length, edition: 1 },
    { offset: grib1.length, size: grib2.length, edition: 2 },
    { offset: grib1.length + grib2.length, size: grib1.length, edition: 1 },
  ]);

  // ArrayBuffer 入参
  assert.equal(scanMessages(multi.buffer).length, 3);

  // 带偏移的视图：offset 相对于视图起点
  const padded = new Uint8Array(multi.length + 5);
  padded.set(multi, 3);
  const view = new Uint8Array(padded.buffer, 3, multi.length);
  assert.deepEqual(scanMessages(view), scanned);

  // 空输入
  assert.deepEqual(scanMessages(new Uint8Array(0)), []);
});

test("scanMessages + 按消息切片 decode/metadata 与整文件结果一致", async () => {
  const scanned = scanMessages(grib2);
  const part = grib2.subarray(scanned[0].offset, scanned[0].offset + scanned[0].size);
  const full = await sdk.decode(grib2);
  const sliced = await sdk.decode(part);
  assert.equal(sliced.ok, true);
  assert.equal(sliced.numMessages, 1);
  const fm = full.messages[0];
  const pm = sliced.messages[0];
  assert.equal(pm.edition, fm.edition);
  assert.deepEqual(Array.from(pm.values), Array.from(fm.values));
  assert.deepEqual(pm.stats, fm.stats);

  const mdFull = await sdk.metadata(grib2);
  const mdPart = await sdk.metadata(part);
  assert.equal(mdPart.ok, true);
  assert.equal(mdPart.messages[0].product.shortName, mdFull.messages[0].product.shortName);
  assert.equal(mdPart.messages[0].product.paramId, mdFull.messages[0].product.paramId);
});

test("scanMessages: 结构非法抛 BAD_GRIB，入参类型错抛 BAD_INPUT", () => {
  assert.throws(
    () => scanMessages(123),
    (e) => e instanceof SimpleGribError && e.code === "BAD_INPUT"
  );
  assert.throws(
    () => scanMessages(new Uint8Array([1, 2, 3])),
    (e) => e instanceof SimpleGribError && e.code === "BAD_GRIB"
  );
  // 魔数正确但长度超过剩余字节
  const trunc = new Uint8Array([0x47, 0x52, 0x49, 0x42, 0, 0, 100, 1]);
  assert.throws(
    () => scanMessages(trunc),
    (e) => e instanceof SimpleGribError && e.code === "BAD_GRIB"
  );
  // 未知版本
  const badEdition = new Uint8Array(grib1);
  badEdition[7] = 3;
  assert.throws(
    () => scanMessages(badEdition),
    (e) => e instanceof SimpleGribError && e.code === "BAD_GRIB"
  );
  // 合法消息尾部带垃圾字节
  const trailing = new Uint8Array(grib2.length + 3);
  trailing.set(grib2);
  assert.throws(
    () => scanMessages(trailing),
    (e) => e instanceof SimpleGribError && e.code === "BAD_GRIB"
  );
});

test("normalizeResult / toBytes 单元行为", async () => {
  const fake = {
    ok: true,
    messages: [
      { edition: 2, values: [1, 2], grid: { lats: [10], lons: [20] } },
      { edition: 1, values: [1.5], grid: {} },
      { edition: 2, grid: { lats: null } },
    ],
  };
  const out = normalizeResult(fake);
  assert.ok(out.messages[0].values instanceof Float32Array);
  assert.ok(out.messages[1].values instanceof Float64Array);
  assert.ok(out.messages[0].grid.lats instanceof Float64Array);
  assert.ok(out.messages[0].grid.lons instanceof Float64Array);
  assert.equal(out.messages[2].grid.lats, null);
  assert.equal(out.messages[2].values, undefined);

  const raw = new Uint8Array([9, 1, 2, 3, 9]);
  const view = new DataView(raw.buffer, 1, 3);
  assert.deepEqual(Array.from(await toBytes(view)), [1, 2, 3]);
  assert.deepEqual(Array.from(await toBytes([1, 2, 3])), [1, 2, 3]);
});
