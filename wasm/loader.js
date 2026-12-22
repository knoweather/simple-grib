/*!
 * simple-grib 通用 JS loader / SDK（浏览器 <script>、Node CJS/ESM 通用，零依赖）
 *
 * 职责只有三件事：
 *   1. 加载 wasm：URL / 本地路径 / ArrayBuffer / TypedArray / Blob / File / Response /
 *      gzip+base64 内联载荷（单文件版）；
 *   2. 匹配 wasm_exec.js：加载胶水并校验 ABI（导入全覆盖、导出齐全），
 *      再与 wasm 自报的 Go 版本（simpleGrib.goVersion()）做严格比对；
 *   3. Promise / TypedArray 化：decode/metadata 一律返回 Promise，入参统一成
 *      Uint8Array，结果里的 values / grid.lats / grid.lons 保证是 TypedArray。
 *
 * 用法（浏览器，先 <script src="loader.js">）：
 *   const sdk = await SimpleGribLoader.load({ wasm: "grib.wasm", glue: "wasm_exec.js" });
 *   const res = await sdk.decode(file);          // File / Blob / ArrayBuffer / Uint8Array ...
 *   res.messages[0].values;                      // Float32Array（GRIB2）或 Float64Array（GRIB1）
 *
 * 用法（Node）：
 *   const { load } = require("./loader.js");
 *   const sdk = await load({ wasm: "wasm/grib.wasm", glue: "wasm/wasm_exec.js" });
 *
 * 底层 Go 绑定（globalThis.simpleGrib）是同步接口；本层只做加载/校验/包装，
 * 不做解码逻辑。返回 {ok:false, errors:[...]} 属于正常业务结果，不 reject；
 * 只有加载、配套校验、入参类型这类调用方错误才 reject（SimpleGribError）。
 */
(function (root, factory) {
  if (typeof module === "object" && module && module.exports) {
    module.exports = factory(root);
  } else {
    root.SimpleGribLoader = factory(root);
  }
})(typeof globalThis !== "undefined" ? globalThis : this, function (global) {
  "use strict";

  const DEFAULT_WASM = "grib.wasm";
  const DEFAULT_GLUE = "wasm_exec.js";
  const DEFAULT_TIMEOUT_MS = 10000;

  // wasm_exec.js 的 Go.run 依赖这些导出；缺一个就说明胶水与模块不是同一代 ABI。
  const REQUIRED_EXPORTS = [
    ["mem", "memory"],
    ["run", "function"],
    ["resume", "function"],
    ["getsp", "function"],
  ];

  /** 加载/校验/入参阶段的错误。code 稳定可判，message 面向人读。 */
  class SimpleGribError extends Error {
    constructor(code, message, details) {
      super(message);
      this.name = "SimpleGribError";
      this.code = code;
      if (details !== undefined) this.details = details;
    }
  }

  // ---------------------------------------------------------------- 环境探测

  const isNode =
    typeof process !== "undefined" &&
    process !== null &&
    typeof process.versions === "object" &&
    process.versions !== null &&
    typeof process.versions.node === "string";

  const hasDocument =
    typeof document !== "undefined" &&
    document !== null &&
    typeof document.createElement === "function";

  function nodeRequire(id) {
    if (!isNode || typeof require !== "function") return null;
    try {
      return require(id);
    } catch (_) {
      return null;
    }
  }

  // ---------------------------------------------------------------- 类型判断

  function isURL(v) {
    return typeof URL === "function" && v instanceof URL;
  }

  function isArrayBuffer(v) {
    return (
      v instanceof ArrayBuffer ||
      Object.prototype.toString.call(v) === "[object ArrayBuffer]"
    );
  }

  function isArrayBufferView(v) {
    return typeof ArrayBuffer === "function" && ArrayBuffer.isView(v);
  }

  function isBinary(v) {
    return isArrayBuffer(v) || isArrayBufferView(v);
  }

  function isPlainObject(v) {
    return v !== null && typeof v === "object" && !isBinary(v);
  }

  // ---------------------------------------------------------------- 字节搬运

  function decodeBase64(b64) {
    const s = String(b64).replace(/\s+/g, "");
    if (typeof global.atob === "function") {
      const bin = global.atob(s);
      const out = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
      return out;
    }
    if (typeof global.Buffer === "function") {
      const buf = global.Buffer.from(s, "base64");
      return new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
    }
    throw new SimpleGribError(
      "BAD_WASM",
      "当前环境没有 atob/Buffer，无法解码 base64 内联 wasm"
    );
  }

  async function gunzip(bytes) {
    if (typeof global.DecompressionStream !== "function") {
      throw new SimpleGribError(
        "NO_GUNZIP",
        "当前环境不支持 DecompressionStream，无法解压 gzip 内联 wasm；请改用 wasm URL 或原始字节"
      );
    }
    try {
      const stream = new global.Blob([bytes])
        .stream()
        .pipeThrough(new global.DecompressionStream("gzip"));
      return new Uint8Array(await new global.Response(stream).arrayBuffer());
    } catch (e) {
      throw new SimpleGribError("BAD_WASM", "解压 gzip 内联 wasm 失败：" + e.message, {
        cause: e,
      });
    }
  }

  function callFetch(ctx, loc) {
    if (typeof ctx.fetch === "function") return ctx.fetch(loc);
    if (typeof global.fetch !== "function") {
      throw new SimpleGribError("LOAD_FAILED", "当前环境没有 fetch，无法读取 " + loc);
    }
    return global.fetch(loc);
  }

  // 字符串/URL → 字节：Node 下本地路径与 file:// 走 fs，其余（浏览器、http/https）走 fetch。
  async function readLocation(loc, ctx) {
    const s = isURL(loc) ? loc.href : String(loc);
    const looksLikeHttp = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(s);
    const isFile = isNode && (s.startsWith("file:") || !looksLikeHttp);
    if (isFile) {
      const fsp = nodeRequire("node:fs/promises");
      const urlmod = nodeRequire("node:url");
      if (fsp && urlmod) {
        const path = s.startsWith("file:") ? urlmod.fileURLToPath(s) : s;
        try {
          const buf = await fsp.readFile(path);
          return new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
        } catch (e) {
          throw new SimpleGribError(
            "LOAD_FAILED",
            "读取" + ctx.kind + "失败：" + path + "（" + e.message + "）",
            { cause: e }
          );
        }
      }
    }
    let res;
    try {
      res = await callFetch(ctx, s);
    } catch (e) {
      if (e instanceof SimpleGribError) throw e;
      throw new SimpleGribError(
        "LOAD_FAILED",
        "读取" + ctx.kind + "失败：" + s + "（" + e.message + "）",
        { cause: e }
      );
    }
    if (!res || res.ok === false) {
      const status = res && res.status !== undefined ? res.status : "?";
      throw new SimpleGribError(
        "LOAD_FAILED",
        "读取" + ctx.kind + "失败：" + s + "（HTTP " + status + "）"
      );
    }
    return new Uint8Array(await res.arrayBuffer());
  }

  /**
   * 任意支持的入参 → Uint8Array 视图（不复制二进制入参；Go 侧本来就会复制一份）。
   * 支持：ArrayBuffer / 任意 TypedArray 或 DataView / number[] /
   *       Blob / File / Response / URL 或路径字符串 / 上述的 Promise。
   */
  async function toBytes(input, ctx) {
    ctx = ctx || {};
    input = await input;
    if (input === undefined || input === null) {
      throw new SimpleGribError(
        "BAD_INPUT",
        "缺少字节参数：需要 Uint8Array / ArrayBuffer / Blob / File / Response / number[] / 路径或 URL"
      );
    }
    if (isArrayBufferView(input)) {
      return new Uint8Array(input.buffer, input.byteOffset, input.byteLength);
    }
    if (isArrayBuffer(input)) {
      return new Uint8Array(input);
    }
    if (Array.isArray(input)) {
      const out = new Uint8Array(input.length);
      for (let i = 0; i < input.length; i++) {
        const n = input[i];
        if (!Number.isInteger(n) || n < 0 || n > 255) {
          throw new SimpleGribError(
            "BAD_INPUT",
            "number[] 的第 " + i + " 项不是 0..255 的整数：" + String(n)
          );
        }
        out[i] = n;
      }
      return out;
    }
    if (typeof input.arrayBuffer === "function") {
      // Blob / File / Response
      const ab = await input.arrayBuffer();
      if (!isArrayBuffer(ab)) {
        throw new SimpleGribError("BAD_INPUT", "arrayBuffer() 没有返回 ArrayBuffer");
      }
      return new Uint8Array(ab);
    }
    if (typeof input === "string" || isURL(input)) {
      return readLocation(input, {
        fetch: ctx.fetch,
        kind: "GRIB 数据",
      });
    }
    throw new SimpleGribError(
      "BAD_INPUT",
      "不支持的字节参数类型：" +
        Object.prototype.toString.call(input) +
        "（需要 Uint8Array / ArrayBuffer / Blob / File / Response / number[] / 路径或 URL）"
    );
  }

  // ---------------------------------------------------------------- 消息扫描

  /**
   * 纯 JS 扫描 GRIB 消息边界，不进入 wasm、不复制输入。
   * 只读每条消息第 0 节头部（GRIB1 8 字节 / GRIB2 16 字节）后直接跳到下一条，
   * 因此大文件上是 O(消息数)。返回每条物理消息的 { offset, size, edition }，
   * offset/size 相对于传入视图。GRIB2 多字段信封按一个物理消息返回（对其切片
   * 调 metadata/decode 会展开成多条逻辑消息）。
   * 结构非法（魔数不对、未知版本、长度越界/截断）抛 SimpleGribError，code=BAD_GRIB。
   */
  function scanMessages(input) {
    let bytes;
    if (isArrayBufferView(input)) {
      bytes = new Uint8Array(input.buffer, input.byteOffset, input.byteLength);
    } else if (isArrayBuffer(input)) {
      bytes = new Uint8Array(input);
    } else {
      throw new SimpleGribError(
        "BAD_INPUT",
        "scanMessages 需要 Uint8Array / ArrayBuffer（或其它视图），收到 " +
          Object.prototype.toString.call(input)
      );
    }

    const out = [];
    const n = bytes.length;
    let off = 0;
    while (off < n) {
      if (n - off < 8) {
        throw new SimpleGribError(
          "BAD_GRIB",
          "GRIB 消息头截断：offset " + off + "，仅剩 " + (n - off) + " 字节"
        );
      }
      if (
        bytes[off] !== 0x47 || // G
        bytes[off + 1] !== 0x52 || // R
        bytes[off + 2] !== 0x49 || // I
        bytes[off + 3] !== 0x42 // B
      ) {
        throw new SimpleGribError(
          "BAD_GRIB",
          "offset " + off + " 处不是 GRIB 消息（魔数不匹配）"
        );
      }
      const edition = bytes[off + 7];
      let size;
      if (edition === 1) {
        // GRIB1：octets 5-7 为 24 位消息总长。
        size = (bytes[off + 4] << 16) | (bytes[off + 5] << 8) | bytes[off + 6];
        if (size < 8) {
          throw new SimpleGribError(
            "BAD_GRIB",
            "offset " + off + " 处 GRIB1 消息长度非法：" + size
          );
        }
      } else if (edition === 2) {
        if (n - off < 16) {
          throw new SimpleGribError(
            "BAD_GRIB",
            "GRIB2 消息头截断：offset " + off + "，仅剩 " + (n - off) + " 字节"
          );
        }
        // GRIB2：octets 9-16 为 64 位消息总长（大端）。
        const hi =
          ((bytes[off + 8] << 24) |
            (bytes[off + 9] << 16) |
            (bytes[off + 10] << 8) |
            bytes[off + 11]) >>>
          0;
        const lo =
          ((bytes[off + 12] << 24) |
            (bytes[off + 13] << 16) |
            (bytes[off + 14] << 8) |
            bytes[off + 15]) >>>
          0;
        if (hi > 0x1fffff) {
          throw new SimpleGribError(
            "BAD_GRIB",
            "offset " + off + " 处 GRIB2 消息长度超出 JS 可精确表示范围"
          );
        }
        size = hi * 4294967296 + lo;
        if (size < 16) {
          throw new SimpleGribError(
            "BAD_GRIB",
            "offset " + off + " 处 GRIB2 消息长度非法：" + size
          );
        }
      } else {
        throw new SimpleGribError(
          "BAD_GRIB",
          "offset " + off + " 处 GRIB 版本不支持：" + edition
        );
      }
      if (off + size > n) {
        throw new SimpleGribError(
          "BAD_GRIB",
          "offset " + off + " 处消息声明 " + size + " 字节，但只剩 " + (n - off) + " 字节"
        );
      }
      out.push({ offset: off, size, edition });
      off += size;
    }
    return out;
  }

  // ---------------------------------------------------------------- wasm 解析

  // 把 options.wasm 归一成 { bytes, location }。location 只在来自路径/URL 时有值，
  // 用于推导同目录的默认 wasm_exec.js。
  async function resolveWasm(spec, ctx) {
    spec = await spec;
    if (spec === undefined || spec === null) spec = DEFAULT_WASM;

    if (typeof spec === "string" || isURL(spec)) {
      const location = isURL(spec) ? spec.href : spec;
      const bytes = await readLocation(location, { fetch: ctx.fetch, kind: "wasm 模块" });
      return { bytes, location };
    }
    // 描述对象只认普通对象；Response/Blob 也有 .bytes()/.arrayBuffer()，必须先排除。
    if (isPlainObject(spec) && typeof spec.arrayBuffer !== "function") {
      if (spec.gzipBase64 !== undefined) {
        return { bytes: await gunzip(decodeBase64(spec.gzipBase64)), location: undefined };
      }
      if (spec.gzip !== undefined) {
        const gz = await toBytes(spec.gzip, ctx);
        return { bytes: await gunzip(gz), location: undefined };
      }
      if (spec.base64 !== undefined) {
        return { bytes: decodeBase64(spec.base64), location: undefined };
      }
      if (spec.bytes !== undefined) return resolveWasm(spec.bytes, ctx);
      if (spec.url !== undefined) return resolveWasm(spec.url, ctx);
    }
    return { bytes: await toBytes(spec, ctx), location: undefined };
  }

  // ---------------------------------------------------------------- 胶水加载

  // 胶水是同目录的兄弟文件（wasm 来自路径/URL 时）；否则退回当前目录的 wasm_exec.js。
  function sibling(spec, name) {
    const s = isURL(spec) ? spec.href : String(spec);
    const cut = Math.max(s.lastIndexOf("/"), s.lastIndexOf("\\"));
    return cut >= 0 ? s.slice(0, cut + 1) + name : name;
  }

  function evalGlueSource(source, name) {
    const tag = String(name || DEFAULT_GLUE).replace(/[\s\\/]+/g, "_");
    try {
      // wasm_exec.js 是经典脚本（IIFE 里挂 globalThis.Go），不是 ES 模块。
      // 用 new Function 求值：浏览器/Node/Worker 通用，且不污染本模块作用域。
      new Function(String(source) + "\n//# sourceURL=" + tag)();
    } catch (e) {
      throw new SimpleGribError(
        "GLUE_LOAD_FAILED",
        "求值 wasm_exec.js 失败：" +
          e.message +
          "（若页面 CSP 禁止 eval，请改用 <script src=\"wasm_exec.js\"> 预加载后传 glue: globalThis.Go）",
        { cause: e }
      );
    }
  }

  function injectScript(src, timeoutMs) {
    return new Promise((resolve, reject) => {
      const doc = global.document;
      const s = doc.createElement("script");
      s.src = src;
      s.async = true;
      let settled = false;
      const timer = setTimeout(() => {
        finish(
          new SimpleGribError("GLUE_LOAD_FAILED", "加载胶水超时：" + src, {
            timeoutMs,
          })
        );
      }, timeoutMs);
      function finish(err) {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        s.onload = s.onerror = null;
        if (err) reject(err);
        else resolve();
      }
      s.onload = () => finish(null);
      s.onerror = () =>
        finish(
          new SimpleGribError(
            "GLUE_LOAD_FAILED",
            "加载胶水失败：" + src + "（路径错误或网络不可达）"
          )
        );
      (doc.head || doc.documentElement).appendChild(s);
    });
  }

  async function loadGlueFromLocation(loc, ctx) {
    const s = isURL(loc) ? loc.href : String(loc);
    // 之前可能已经有别的胶水挂过 globalThis.Go：必须确认这次加载真的重新定义了它，
    // 否则会把旧胶水误当成刚加载的这份。
    const prevGo = global.Go;
    if (hasDocument) {
      // 浏览器：<script src> 走正常加载链路，不受 CSP unsafe-eval 限制，也方便调试/缓存。
      await injectScript(s, ctx.timeoutMs);
    } else {
      // Node / Worker：读源码后在全局作用域求值。
      const bytes = await readLocation(s, { fetch: ctx.fetch, kind: "wasm_exec.js 胶水" });
      evalGlueSource(new TextDecoder("utf-8").decode(bytes), s);
    }
    if (typeof global.Go !== "function" || global.Go === prevGo) {
      throw new SimpleGribError(
        "GLUE_LOAD_FAILED",
        "已加载 " + s + "，但它没有定义 globalThis.Go（不是 Go 工具链自带的 wasm_exec.js？）"
      );
    }
    return global.Go;
  }

  // options.glue 归一成 Go 构造器：
  //   省略 / "auto" → 已预加载的 globalThis.Go，否则用 wasm 同目录的 wasm_exec.js
  //   函数          → 直接当 Go 构造器（如 <script> 预加载后的 globalThis.Go）
  //   { Go }        → 同上
  //   { source }    → 源码字符串，直接求值
  //   string / URL / { url } / { path } → 加载该位置
  async function resolveGo(glue, ctx) {
    if (glue === undefined || glue === null || glue === "auto") {
      if (typeof global.Go === "function") return global.Go;
      glue = ctx.wasmLocation
        ? sibling(ctx.wasmLocation, DEFAULT_GLUE)
        : DEFAULT_GLUE;
    }
    const g = await glue;
    if (typeof g === "function") return g;
    if (g && typeof g === "object") {
      if (typeof g.Go === "function") return g.Go;
      if (typeof g.source === "string") {
        const prevGo = global.Go;
        evalGlueSource(g.source, g.name || "wasm_exec.js");
        if (typeof global.Go !== "function" || global.Go === prevGo) {
          throw new SimpleGribError(
            "GLUE_LOAD_FAILED",
            "options.glue.source 求值后没有定义 globalThis.Go"
          );
        }
        return global.Go;
      }
      if (g.url !== undefined) return loadGlueFromLocation(g.url, ctx);
      if (g.path !== undefined) return loadGlueFromLocation(g.path, ctx);
    }
    if (typeof g === "string" || isURL(g)) return loadGlueFromLocation(g, ctx);
    throw new SimpleGribError(
      "GLUE_MISSING",
      "找不到 wasm_exec.js 胶水：请传 glue 选项（URL/路径/源码/Go 构造器），" +
        "或先用 <script src=\"wasm_exec.js\"> 预加载（它必须与构建 wasm 的 Go 工具链同版本）"
    );
  }

  // ---------------------------------------------------------------- 配套校验

  /**
   * 校验胶水与 wasm 模块的 ABI 是否配套：
   *   - wasm 需要的每一个导入，胶水的 importObject 里都必须有对应类型的东西；
   *   - 胶水 Go.run 依赖的导出（mem/run/resume/getsp）模块必须都有。
   * 胶水比模块新（多出未用到的导入）是允许的；旧胶水缺导入会在这里被挡下，
   * 而不是等到实例化时报一句难懂的 LinkError。
   */
  function inspectAbi(go, module) {
    if (!go || (typeof go !== "object" && typeof go !== "function")) {
      throw new SimpleGribError("GLUE_INVALID", "glue 不是有效的 Go 构造器/实例");
    }
    if (typeof go.run !== "function" || !go.importObject || typeof go.importObject !== "object") {
      throw new SimpleGribError(
        "GLUE_INVALID",
        "glue 缺少 run()/importObject：它不是 Go 工具链的 wasm_exec.js 提供的 Go 类"
      );
    }
    const imports = WebAssembly.Module.imports(module);
    const exports = WebAssembly.Module.exports(module);

    const missingImports = [];
    for (const imp of imports) {
      const ns = go.importObject[imp.module];
      const val = ns && ns[imp.name];
      let ok = false;
      if (imp.kind === "function") ok = typeof val === "function";
      else if (imp.kind === "memory") ok = val instanceof WebAssembly.Memory;
      else if (imp.kind === "table") ok = val instanceof WebAssembly.Table;
      else if (imp.kind === "global") ok = val instanceof WebAssembly.Global;
      if (!ok) missingImports.push(imp.module + "." + imp.name + " (" + imp.kind + ")");
    }

    const exportKinds = new Map(exports.map((e) => [e.name, e.kind]));
    const missingExports = [];
    for (const [name, kind] of REQUIRED_EXPORTS) {
      if (exportKinds.get(name) !== kind) missingExports.push(name + " (" + kind + ")");
    }

    return {
      ok: missingImports.length === 0 && missingExports.length === 0,
      missingImports,
      missingExports,
      importCount: imports.length,
    };
  }

  function abiMismatchMessage(abi) {
    const parts = [];
    if (abi.missingImports.length) {
      parts.push("胶水缺少 wasm 需要的导入：" + abi.missingImports.join(", "));
    }
    if (abi.missingExports.length) {
      parts.push("wasm 缺少胶水需要的导出：" + abi.missingExports.join(", "));
    }
    return (
      "wasm_exec.js 与 wasm 模块不配套（ABI 不匹配）：" +
      parts.join("；") +
      "。请使用与构建该 wasm 完全相同的 Go 工具链里的 wasm_exec.js" +
      "（$(go env GOROOT)/lib/wasm/wasm_exec.js），不要混用版本"
    );
  }

  // 期望值写全版本（go1.27.5）时要求精确一致；只写主次版本（go1.27）时允许匹配 go1.27.x。
  function goVersionMatches(expected, actual) {
    const e = String(expected).trim();
    const a = String(actual).trim();
    if (!e || !a) return false;
    if (e === a) return true;
    const parts = e.split(".");
    if (parts.length <= 2) return a === e || a.startsWith(e + ".");
    return false;
  }

  // 等 Go main() 注册 simpleGrib。go.run 在第一个 await 之前是同步执行的，
  // 正常情况下一轮就拿到；轮询只是给未来留余量，并在 run 提前退出时快速失败。
  async function waitForApi(ctx) {
    const start = Date.now();
    for (;;) {
      const api = global.simpleGrib;
      if (api && typeof api === "object" && typeof api.decode === "function") return api;
      if (ctx.runError) {
        throw new SimpleGribError(
          "BOOT_FAILED",
          "Go 运行时启动失败：" +
            (ctx.runError && ctx.runError.message ? ctx.runError.message : String(ctx.runError)) +
            "（多半是 wasm_exec.js 与 wasm 模块版本不配套）",
          { cause: ctx.runError }
        );
      }
      if (ctx.runDone) {
        throw new SimpleGribError(
          "BOOT_FAILED",
          "Go 程序已退出但没有注册 simpleGrib（构建目标不是 ./wasm 入口？）"
        );
      }
      if (Date.now() - start > ctx.timeoutMs) {
        throw new SimpleGribError(
          "BOOT_TIMEOUT",
          "等待 simpleGrib 就绪超时（" + ctx.timeoutMs + " ms）"
        );
      }
      await new Promise((r) => setTimeout(r, 4));
    }
  }

  // ---------------------------------------------------------------- 结果归一

  function asTypedArray(v, Ctor) {
    if (isArrayBufferView(v)) return v;
    if (isArrayBuffer(v)) return new Ctor(v);
    if (Array.isArray(v)) return Ctor.from(v);
    return v;
  }

  /**
   * 保证结果里的数值/坐标是 TypedArray：
   *   - messages[i].values：GRIB2 用 Float32Array，GRIB1 用 Float64Array（edition === 1）；
   *   - messages[i].grid.lats / lons：Float64Array。
   * Go 绑定层本来就直接产出 TypedArray（不经 JSON）；这里再做一层兜底，
   * 让替换实现/序列化路径也不会把大数组退化成普通数组。
   */
  function normalizeResult(res) {
    if (!res || typeof res !== "object") {
      throw new SimpleGribError("BAD_RESULT", "wasm 返回了非对象结果");
    }
    const msgs = res.messages;
    if (Array.isArray(msgs)) {
      for (const m of msgs) {
        if (!m || typeof m !== "object") continue;
        if (m.values !== undefined && m.values !== null) {
          m.values = asTypedArray(m.values, m.edition === 1 ? Float64Array : Float32Array);
        }
        const g = m.grid;
        if (g && typeof g === "object") {
          if (g.lats !== undefined && g.lats !== null) g.lats = asTypedArray(g.lats, Float64Array);
          if (g.lons !== undefined && g.lons !== null) g.lons = asTypedArray(g.lons, Float64Array);
        }
      }
    }
    return res;
  }

  // ---------------------------------------------------------------- SDK 包装

  function pickOptions(opts, valuesDefault) {
    const o = opts && typeof opts === "object" ? opts : {};
    return {
      values: typeof o.values === "boolean" ? o.values : valuesDefault,
      points: typeof o.points === "boolean" ? o.points : true,
      perPoint: o.perPoint === true,
    };
  }

  // Go wasm 是单线程同步执行：并发的 decode/metadata 调用在这里排队串行化，
  // 保证调用顺序确定，也避免 JS 回调里重入解码时互相踩栈。
  function createSdk(api, info, fetchImpl) {
    let tail = Promise.resolve();

    function enqueue(label, fn) {
      const p = tail.then(fn);
      // 失败不阻塞队列：tail 永远是一条"已消化"的链。
      tail = p.then(
        () => undefined,
        () => undefined
      );
      return p;
    }

    function callRaw(method, bytes, opts) {
      let res;
      try {
        res = api[method](bytes, opts);
      } catch (e) {
        throw new SimpleGribError(
          "WASM_PANIC",
          "simpleGrib." + method + " 抛出异常：" + (e && e.message ? e.message : String(e)),
          { cause: e }
        );
      }
      return normalizeResult(res);
    }

    const sdk = {
      /** 绑定层版本（与 wasm 里的 simpleGrib.version() 一致）。 */
      version() {
        return typeof api.version === "function" ? String(api.version()) : "";
      },
      /** 构建这份 wasm 的 Go 工具链版本（如 "go1.27.1"），用于和胶水配套校验。 */
      goVersion() {
        return typeof api.goVersion === "function" ? String(api.goVersion()) : "";
      },
      /** 加载期信息：{ wasmGoVersion, glueImports, importCount }。 */
      info() {
        return Object.assign({}, info);
      },
      /**
       * 完整解码（元数据 + 数值 + 坐标）。默认 { values: true, points: true, perPoint: false }。
       * @returns {Promise<object>} 结果对象；values 为 TypedArray，业务错误看 res.ok / res.errors。
       */
      decode(input, opts) {
        return enqueue("decode", async () => {
          const bytes = await toBytes(input, { fetch: fetchImpl });
          return callRaw("decode", bytes, pickOptions(opts, true));
        });
      },
      /**
       * 只取元数据（不碰 section 7）。默认 { values: false, points: true, perPoint: false }。
       * @returns {Promise<object>}
       */
      metadata(input, opts) {
        return enqueue("metadata", async () => {
          const bytes = await toBytes(input, { fetch: fetchImpl });
          return callRaw("metadata", bytes, pickOptions(opts, false));
        });
      },
    };
    // 需要绕过包装直接调底层同步 API 时用 sdk.raw。
    Object.defineProperty(sdk, "raw", { value: api, enumerable: false });
    return sdk;
  }

  // ---------------------------------------------------------------- 加载入口

  /**
   * 加载 wasm 与配套胶水，返回 Promise<SDK>。
   *
   * @param {object} [options]
   * @param {*}       [options.wasm="grib.wasm"] wasm 来源：URL/路径/ArrayBuffer/TypedArray/Blob/Response，
   *                  或 { gzipBase64 } / { gzip } / { base64 } / { bytes } / { url }
   * @param {*}       [options.glue] wasm_exec.js 来源：省略则用已加载的 globalThis.Go，
   *                  否则用 wasm 同目录的 wasm_exec.js；也接受 URL/路径/源码/Go 构造器
   * @param {string}  [options.goVersion] 期望的 Go 版本（如 "go1.27.1" 或 "go1.27"）；
   *                  给出时与 wasm 自报版本严格比对，不一致 reject（GO_VERSION_MISMATCH）
   * @param {Function}[options.fetch] 自定义 fetch（代理、鉴权、本地缓存等）
   * @param {number}  [options.timeoutMs=10000] 胶水加载与等待 simpleGrib 就绪的超时
   * @param {string[]}[options.argv] 传给 Go 运行时的 argv
   * @param {object}  [options.env] 传给 Go 运行时的环境变量
   * @returns {Promise<object>} SDK：{ version(), goVersion(), info(), decode(), metadata(), raw }
   */
  async function load(options) {
    const opts = options && typeof options === "object" ? options : {};
    const timeoutMs =
      typeof opts.timeoutMs === "number" && opts.timeoutMs > 0
        ? opts.timeoutMs
        : DEFAULT_TIMEOUT_MS;
    const ctx = { fetch: opts.fetch, timeoutMs };

    // 1) wasm 字节 + 胶水构造器（先解析 wasm 位置，才能推导同目录的默认胶水）
    const wasm = await resolveWasm(opts.wasm, ctx);
    const GoCtor = await resolveGo(opts.glue, {
      fetch: ctx.fetch,
      timeoutMs,
      wasmLocation: wasm.location,
    });

    // 2) 编译模块并做 ABI 配套校验
    let module;
    try {
      module = await WebAssembly.compile(wasm.bytes);
    } catch (e) {
      throw new SimpleGribError(
        "WASM_INVALID",
        "不是有效的 WebAssembly 模块：" + (e && e.message ? e.message : String(e)),
        { cause: e }
      );
    }

    let go;
    try {
      go = new GoCtor();
    } catch (e) {
      throw new SimpleGribError(
        "GLUE_INVALID",
        "实例化 Go 胶水失败：" + (e && e.message ? e.message : String(e)),
        { cause: e }
      );
    }
    if (Array.isArray(opts.argv)) go.argv = opts.argv.slice();
    if (opts.env && typeof opts.env === "object") go.env = Object.assign({}, opts.env);

    const abi = inspectAbi(go, module);
    if (!abi.ok) {
      throw new SimpleGribError("GLUE_MISMATCH", abiMismatchMessage(abi), abi);
    }

    // 3) 实例化 + 启动 Go 运行时（main 里 select{} 阻塞，不能 await go.run）
    let instance;
    try {
      instance = await WebAssembly.instantiate(module, go.importObject);
    } catch (e) {
      throw new SimpleGribError(
        "WASM_INSTANTIATE",
        "WebAssembly 实例化失败：" +
          (e && e.message ? e.message : String(e)) +
          "（多半是 wasm_exec.js 与 wasm 模块版本不配套）",
        { cause: e }
      );
    }

    const prevApi = global.simpleGrib;
    global.simpleGrib = undefined;
    const boot = { runError: null, runDone: false, timeoutMs };
    try {
      Promise.resolve(go.run(instance)).then(
        () => {
          boot.runDone = true;
        },
        (e) => {
          boot.runError = e;
          boot.runDone = true;
        }
      );
    } catch (e) {
      boot.runError = e;
      boot.runDone = true;
    }

    let api;
    try {
      api = await waitForApi(boot);
    } catch (e) {
      // 启动失败时把原来的全局引用还回去，避免误伤此前已加载的实例
      if (global.simpleGrib === undefined && prevApi !== undefined) global.simpleGrib = prevApi;
      throw e;
    }

    // 4) Go 版本严格比对（wasm 自报 runtime.Version()，胶水必须同工具链）
    const wasmGoVersion =
      typeof api.goVersion === "function" ? String(api.goVersion()) : "";
    if (opts.goVersion !== undefined && opts.goVersion !== null && opts.goVersion !== "") {
      if (!wasmGoVersion) {
        throw new SimpleGribError(
          "GO_VERSION_MISMATCH",
          "无法校验 Go 版本：这份 wasm 没有暴露 simpleGrib.goVersion()（重新用 ./wasm 构建即可）",
          { expected: String(opts.goVersion), actual: "" }
        );
      }
      if (!goVersionMatches(opts.goVersion, wasmGoVersion)) {
        throw new SimpleGribError(
          "GO_VERSION_MISMATCH",
          "Go 版本不匹配：wasm 由 " +
            wasmGoVersion +
            " 构建，期望 " +
            String(opts.goVersion) +
            "；请改用同一工具链的 wasm_exec.js 或去掉 goVersion 断言",
          { expected: String(opts.goVersion), actual: wasmGoVersion }
        );
      }
    }

    return createSdk(
      api,
      {
        wasmGoVersion,
        glueImports: abi.importCount,
      },
      opts.fetch
    );
  }

  const api = { load, SimpleGribError, toBytes, normalizeResult, scanMessages };
  return api;
});
