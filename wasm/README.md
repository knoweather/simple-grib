# wasm — 在浏览器 / Node 里跑 simple-grib

把库编成 WebAssembly，前端直接解码 GRIB1/GRIB2：**数据不出浏览器**，没有后端、没有 C 依赖。

## 构建

```sh
# 1) 编译 wasm 模块
GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o wasm/grib.wasm ./wasm

# 2) 拷贝与当前 Go 版本配套的胶水（版本必须一致，别用别处的）
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" wasm/

# 3) 起个本地服务器打开查看器（file:// 下 fetch 拿不到 .wasm）
cd wasm && python3 -m http.server 8000 # 然后浏览器开 http://localhost:8000/viewer.html
```

想省掉"起服务器"这一步，就打一个单文件版（内联 `loader.js` + 胶水 + gzip 后的 wasm，约 3.6 MB，双击即用）：

```sh
go run ./wasm/tools/mkstandalone \
 -html wasm/viewer.html -wasm wasm/grib.wasm \
 -glue "$(go env GOROOT)/lib/wasm/wasm_exec.js" \
 -out wasm/viewer.standalone.html
```

> Go 1.27 的胶水是 `lib/wasm/wasm_exec.js`（老版本叫 `misc/wasm/wasm_exec.js` / `wasm_exec.html`）。
> 仓库不提交 `grib.wasm` / `wasm_exec.js` / `viewer.standalone.html`（构建产物，且胶水与工具链版本强绑定），
> 已在 `.gitignore` 里排除。

## JS API

模块加载后（`go.run(instance)`）会在 `globalThis` 上挂一个 `simpleGrib`：

```js
const bytes = new Uint8Array(await file.arrayBuffer());

// 全量：元数据 + 数值 + 坐标
const res = simpleGrib.decode(bytes, { values: true, points: true, perPoint: true });

// 只要元数据（不碰 section 7，大文件秒回）
const md = simpleGrib.metadata(bytes);

simpleGrib.version(); // 绑定层版本，如 "0.1.2"
simpleGrib.goVersion(); // 构建这份 wasm 的 Go 版本，如 "go1.27.1"（loader 用它做胶水配套校验）
```

| 入参 | 类型 | 说明 |
|---|---|---|
| `bytes` | `Uint8Array` \| `ArrayBuffer` \| 任意 TypedArray \| `number[]` | 一段或多段拼接的 GRIB 字节流（GRIB1 与 GRIB2 均可） |
| `opts.values` | `bool`（默认 `decode` 为 true、`metadata` 为 false） | 是否解码数值 |
| `opts.points` | `bool`（默认 true） | 是否生成坐标 |
| `opts.perPoint` | `bool`（默认 false） | 规则网格是否把"行纬度/列经度"展开成与 `values` 逐点对齐的完整数组 |

返回对象：

```
{
 ok: bool, bytes, numMessages,
 messages: [{
 index, offset, size,
 edition, // 1 或 2：段编号/码空间随版本不同，先看它
 discipline, disciplineName, // 表 0.0 的名字（仅 GRIB2；GRIB1 无此概念）
 sections: [0,1,3,4,5,6,7],
 sectionSizes: [298426, 21, ...], // 与 sections 一一对应
 identification: { centre, centreName, subCentre, masterTableVersion, localTableVersion,
 referenceTime, // RFC3339 UTC
 productionStatus, productionStatusName, // 表 1.3
 typeOfProcessedData, typeOfProcessedDataName, // 表 1.4
 calendarTemplate }, // -1 = section 1 未带日历定义
 product: { templateNumber, templateName,
 parameterCategory, parameterNumber, parameterName,
 shortName, paramId, // ecCodes 概念查询（paramdb）：按参数+层次起变量名直接用；未命中 = "unknown" / 0
 typeOfGeneratingProcess, nv,
 forecastTime: { unit, raw, seconds, overflow },
 // levelValue = 解码后的层数值（scaleFactor 已作用到 scaledValue，如 100 层 500 hPa → 50000）；
 // hasValue=false（层值缺失）时 levelValue 缺省。scale 是同值的历史别名，保留兼容。
 level1: { type, typeName, levelValue?, scale, hasValue }, level2: {...} }, // typeName = 表 4.5
 grid: { templateNumber, templateName, ni, nj, numPoints, quasiRegular,
 shapeOfEarth, radius,
 coordinateMode: "rowsCols" | "perPoint" | "",
 pointsError?, lats: Float64Array, lons: Float64Array },
 dataRep: { templateNumber, templateName, numValues },
 values: Float32Array | Float64Array,
 // 仅 opts.values=true。GRIB2 是 Float32Array（binary32 原生）；
 // GRIB1 是 Float64Array（取值公式在 float64 下算，原生精度）
 stats: { count, min, max, mean, nanCount },
 errors: [ "...", ... ] // 该条消息内部的失败原因（不连坐其它消息）
 }],
 errors: [ ... ] // 文件级失败（连索引都建不起来时）
}
```

码表名（`disciplineName` / `centreName` / `productionStatusName` / `typeName` / `*TemplateName`）
都由 Go 侧查好带出来 —— 前端不必再抄一遍 WMO 表。GRIB1 的层类型名 / 网格类型名 /
时间单位名来自 `grib1` 包的表 3 / 表 6 / 表 4（GRIB2 的对应码查表 4.5 / 3.x / 4.4）；
GRIB1 参数名要按 (中心, 表版本) 注册表 2（`grib1.RegisterTable2`）才有值，未注册时为空串。

GRIB1 消息的 `identification.productionStatus` / `typeOfProcessedData` 为 -1（该版本无此概念）；
`product.templateNumber` / `dataRep.templateNumber` 也为 -1。

`product.shortName` / `product.paramId` 与 `paramdb` 概念查询同源，和 ecCodes 的
`shortName` / `paramId` 语义一致：同一个参数号在不同层/不同统计类型下 shortName 可能不同
（如 2 米温度 `2t` vs 等压面温度 `t`），所以前端按"参数 + 层次"分组建变量时直接用这两个字段，
不必在 JS 里重查表。概念链没命中时按 ecCodes 的未命中视图给 `"unknown"` / `0`（GRIB1 同样适用）。
层值用 `level1.levelValue`（`hasValue=false` 时缺省，`0` 是合法值）；`scale` 只是同值旧名。

### 坐标的两种语义

- `coordinateMode: "rowsCols"` —— 规则 / Gaussian 网格：`grid.lats` 是 **Nj 个行纬度**，
 `grid.lons` 是 **Ni 个列经度**（可分离，省 O(点数) 内存）。第 j 行第 i 列 = `(lats[j], lons[i])`。
- `coordinateMode: "perPoint"` —— 投影网格（3.20/3.30）本来就逐点；或你显式传了
 `perPoint: true` 把规则网格展开。此时 `lats[i]` / `lons[i]` 与 `values[i]` **严格同序**，
 扫描方向（WE:SN、NS、交替行等）已由库处理掉，前端可以无脑逐点配对。

### 大文件：先扫描边界，再按消息懒解码

多消息大文件不要整段交给 wasm。用 loader 的纯 JS 扫描器拿到物理消息边界，再按需
对单条消息切片调用 `metadata` / `decode`：

```js
const sdk = await SimpleGribLoader.load({ wasm: "grib.wasm", glue: "wasm_exec.js" });
const bytes = new Uint8Array(await file.arrayBuffer());

// 1) 只读第 0 节头部，O(消息数)，不进入 wasm、不复制字节
const parts = SimpleGribLoader.scanMessages(bytes); // [{ offset, size, edition }, ...]

// 2) 每条消息单独取元数据：wasm 每次只拷贝一条消息
const metas = [];
for (const p of parts) {
  const md = await sdk.metadata(bytes.subarray(p.offset, p.offset + p.size));
  metas.push({ ...p, messages: md.messages });
}

// 3) 用户选中变量/图层时，只解对应的一条消息
const p = parts[index];
const res = await sdk.decode(bytes.subarray(p.offset, p.offset + p.size), {
  values: true,
  points: true,
});
res.messages[0].values; // Float64Array（GRIB1）或 Float32Array（GRIB2）
```

- `scanMessages` 接受 `Uint8Array` / `ArrayBuffer` / 任意 TypedArray 视图，返回的
  `offset` / `size` 相对于传入视图；`GRIB1` 读 octets 5-7，`GRIB2` 读 octets 9-16。
  结构非法（魔数不对、未知版本、长度越界/截断）抛 `SimpleGribError`，`code = "BAD_GRIB"`。
- 切片结果的 `offset` 是相对切片起点的（经典单消息为 0），`size` 是该消息长度；要还原
  文件内位置用 `parts[i].offset` / `parts[i].size`。
- GRIB2 多字段信封在 `scanMessages` 里算一个物理消息；对该切片调 `metadata` /
  `decode` 时，库会把它展开成多条逻辑消息（每条 `offset` 都是信封起点）。
- 没有改任何既有 API：`decode()` / `metadata()` 本身就能处理单条消息切片。整文件一次
  `decode()` 仍然可用，只是峰值内存和耗时随消息数线性增长；懒解码把 wasm 内存压到
  单条消息量级，上传解析通常 < 1 s。

## 通用 JS loader / SDK（`loader.js`）

`loader.js` 是一层零依赖、浏览器 `<script>` 与 Node（CJS/ESM）通用的薄封装，
负责三件事：**加载 wasm**、**匹配 `wasm_exec.js`**、**把结果转成 Promise / TypedArray**。
`viewer.html` 与单文件版都走它；自己的页面/脚本也可以直接复用。

```js
// 浏览器：<script src="loader.js"></script>，然后
const sdk = await SimpleGribLoader.load({
  wasm: "grib.wasm",       // 默认值
  glue: "wasm_exec.js",    // 省略则用已预加载的 globalThis.Go，否则取 wasm 同目录的 wasm_exec.js
  goVersion: "go1.27.1",   // 可选：严格断言（只写 "go1.27" 时按前缀匹配 go1.27.x）
});

const res = await sdk.decode(file); // File / Blob / ArrayBuffer / TypedArray / Response / number[] / 路径 / URL
res.messages[0].values;             // Float32Array（GRIB2）或 Float64Array（GRIB1）
res.messages[0].grid.lats;          // Float64Array

const md = await sdk.metadata(file); // 只出元数据，不碰 section 7
sdk.version();    // 绑定层版本
sdk.goVersion();  // 构建 wasm 的 Go 版本
```

```js
// Node（CommonJS；ESM 下 `import loader from "./loader.js"` 亦可）
const { load } = require("./loader.js");
const sdk = await load({ wasm: "wasm/grib.wasm", glue: "wasm/wasm_exec.js" });
const res = await sdk.decode(require("fs").readFileSync("a.grib2"));
```

### 加载

| 入参 | 支持的形式 |
|---|---|
| `wasm` | URL / 本地路径（Node）/ `ArrayBuffer` / 任意 TypedArray / `Blob` / `Response` / `{ url }` / `{ bytes }` / `{ base64 }` / `{ gzip }` / `{ gzipBase64 }`（单文件版内联载荷） |
| `glue` | 省略 → 已加载的 `globalThis.Go`，否则 wasm 同目录的 `wasm_exec.js`；也接受 URL/路径、`{ source }` 源码、`{ url }`/`{ path }`、`Go` 构造器、`{ Go }` |
| `fetch` | 自定义 fetch（代理、鉴权、缓存） |
| `timeoutMs` | 胶水加载与等待 `simpleGrib` 就绪的超时，默认 10000 ms |
| `argv` / `env` | 透传给 Go 运行时 |

浏览器里胶水走 `<script src>` 注入（不受 CSP `unsafe-eval` 限制）；Node / Worker 里读源码后求值。

### 匹配 `wasm_exec.js`

胶水与工具链版本强绑定，loader 在实例化**之前**做 ABI 校验，不配套直接拒绝：

1. **导入全覆盖**：`WebAssembly.Module.imports()` 里的每个 `gojs.*` 导入，胶水的
   `importObject` 必须提供且类型正确（函数 / memory / table / global）；旧胶水缺导入会报
   `GLUE_MISMATCH`，而不是等实例化时抛难懂的 `LinkError`。新胶水多出未用到的导入是允许的。
2. **导出齐全**：`Go.run` 依赖的 `mem` / `run` / `resume` / `getsp` 必须都在模块导出里。
3. **Go 版本断言**：`goVersion` 选项与 wasm 自报的 `simpleGrib.goVersion()`（即
   `runtime.Version()`）严格比对，不一致报 `GO_VERSION_MISMATCH`。`wasm_exec.js` 文件本身
   不带版本号，所以不传 `goVersion` 时只能保证 ABI 层面配套；要锁死工具链就显式传它。

### Promise 与 TypedArray 语义

- `sdk.decode()` / `sdk.metadata()` **永远返回 Promise**（底层同步 API 包在微任务里）；
  并发调用在内部排队串行执行，顺序确定，互不踩栈。
- 入参统一归一成 `Uint8Array`（TypedArray 视图按 `byteOffset/byteLength` 切片，不复制；
  `Blob`/`File`/`Response`/路径/URL 异步读取）。
- 结果里的 `messages[i].values`、`grid.lats`、`grid.lons` 保证是 TypedArray：
  GRIB2 `values` 为 `Float32Array`，GRIB1 为 `Float64Array`（原生精度），坐标为 `Float64Array`。
- **业务失败不 reject**：GRIB 字节损坏等返回 `{ ok: false, errors: [...] }`（fail-loud，
  与库语义一致）；只有加载、配套校验、入参类型这类调用方错误才 reject 为 `SimpleGribError`。

### 错误码（`err.code`）

| code | 含义 |
|---|---|
| `BAD_INPUT` | 字节参数类型不支持 / `number[]` 含非 0..255 整数 |
| `BAD_GRIB` | `scanMessages` 扫描到非法/截断/版本不支持的消息边界 |
| `LOAD_FAILED` | 读 wasm、胶水或 GRIB 文件失败（路径/HTTP） |
| `GLUE_MISSING` | 没传 `glue`、也没有可用的 `globalThis.Go` |
| `GLUE_LOAD_FAILED` | 胶水加载/求值失败，或加载完没有定义 `globalThis.Go` |
| `GLUE_INVALID` | 传进来的不是 Go 工具链的 `Go` 类（缺 `run()` / `importObject`） |
| `GLUE_MISMATCH` | ABI 不配套（缺导入/缺导出），`err.details` 带 `missingImports` / `missingExports` |
| `WASM_INVALID` | 字节不是合法 WebAssembly 模块 |
| `WASM_INSTANTIATE` | 实例化失败（多为胶水与模块不配套） |
| `BOOT_FAILED` / `BOOT_TIMEOUT` | Go 运行时启动失败或等待 `simpleGrib` 超时 |
| `GO_VERSION_MISMATCH` | `goVersion` 断言不通过，`err.details` 带 `expected` / `actual` |
| `NO_GUNZIP` / `BAD_WASM` | 环境不支持 `DecompressionStream` / gzip 内联载荷解压失败 |
| `WASM_PANIC` / `BAD_RESULT` | 底层调用抛异常 / 返回了非对象结果 |

### 测试

`wasm/loader.test.mjs` 用 Node 自带测试运行器覆盖加载、配套校验、Promise/TypedArray
语义与全部错误路径：

```sh
GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o wasm/grib.wasm ./wasm
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" wasm/wasm_exec.js
node --test wasm/loader.test.mjs
```

## 浏览器查看器

`viewer.html` 是个单文件查看器（通过 `loader.js` 加载 wasm），拖入 `.grib2` 就出结果：

- **拖拽即解析**：整个窗口都是放置区；数据不出本机（浏览器里直接解码）
- **消息列表**：多消息文件逐条列出（参数名、中心、网格尺寸、值数、层级），`←/→` 切换
- **场渲染**：规则经纬 / Gaussian 网格画成栅格（自动处理蛇形扫描与南北朝向），
 投影网格（3.20/3.30）自动改画散点；4 种色阶 + 自动量程 + 手动 min/max + 悬停读数（值 / lat / lon / 索引）
- **元数据**：identification / product / grid / data representation / 每个 section 的字节数，
 码表名（0.0 / 1.3 / 1.4 / 4.5、模板名）都在 Go 侧查好带出来，前端不抄 WMO 表
- **数值**：统计摘要 + 前 200 行（含逐点经纬度）表格；导出全部值 CSV / 导出 PNG / 复制元数据 JSON
- **fail-loud 可视化**：每条消息自己的错误单独展示，不连坐其它消息

`window.__viewerReady` 在每次解析结束后置 true，方便写自动化冒烟测试。
`?sample=N` 会按 `SAMPLES` 表里第 N 个样本自动载入（从仓库根目录起服务器时可用）。

## wasm 兼容性说明

在 `GOOS=js GOARCH=wasm` 下 `go build ./...` 全部包均通过编译；CI 在 Linux 上用
Node 跑完整测试（`go test -exec="$(go env GOROOT)/lib/wasm/go_js_wasm_exec" ./...`）。

| 包 | Linux 宿主（CI） | Windows 宿主（本地实测） |
|---|---|---|
| `spec` `grid` `gribw` `internal/octetio` `probe` `cmd/gribdump` `wasm` | 全部通过 | 全部通过 |
| 根包 | 全部通过 | 2 个读目录用例失败（见下），其余通过 |
| `pack` | 全部通过 | 1 个读目录用例失败 |
| `bench/p7_decode_bench` `cmd/specgen` | — 无测试文件 | — |

三处与库逻辑无关的环境/平台差异：

1. **读目录**：Go 的 js/wasm `syscall.Open` 在 **Windows 宿主**上不支持 `O_DIRECTORY`
  （`syscall/fs_js.go`：Node 的 libuv 在 Windows 上没这个常量）；Linux 宿主下正常。
  受影响：`pack/xcheck_test.go`、`xcheck_p8_a_differential_test.go`、
  `xcheck_p8_a_parallel_test.go`。
2. **宿主专属检查自动 skip**：`xcheck_p6_a_cli_test.go`（起 `go build` 子进程）与
  `FuzzOpen`（fuzz 需要宿主覆盖插桩）在 js/wasm 下 `t.Skip`，不计为失败。
3. **跨架构浮点**：坐标锚按平台分流——已记录的 amd64 / darwin-arm64 构建继续做
  packed-float64 sha256 逐位断言；wasm 等其它平台改验 192 个采样点
  （`grid_anchor_test.go`，≤1e-9°）。wasm 与 amd64 的实际差仍是 **1~4 ulp**
  （≈1e-14 度），采样容差有六个数量级余量，真正的公式/扫描序回归仍会失败。
  根因两条：`GOAMD64=v3` 的 FMA 融合，以及 `math.Exp`/`math.Pow` 的 amd64
  汇编实现与 wasm 通用实现不同。

### 怎么在 Node 里跑 wasm 测试

```sh
export GOOS=js GOARCH=wasm CGO_ENABLED=0

# Linux/macOS（CI 同款）：工具链自带的 bash 包装器
go test -count=1 -exec="$(go env GOROOT)/lib/wasm/go_js_wasm_exec" ./...

# Windows：go_js_wasm_exec 是 bash 脚本，改用 node 直接跑胶水
go test -c -o /tmp/x.test.wasm ./grid
node "$(go env GOROOT)/lib/wasm/wasm_exec_node.js" /tmp/x.test.wasm -test.v
```

> 注意两点：① 宿主的全部环境变量会被塞进 wasm 实例，Windows 上很容易撞
> `Error: total length of command line and environment variables exceeds limit`，
> 用 `env -i PATH=... ` 起个干净环境即可；② 测试用例里读 `testdata/` 用的是相对路径，
> 所以要 `cd` 到包目录再跑（`go test` 平时就是这么做的）。

## 已知限制

- **不支持的字节参数**：`bytes` 必须是 TypedArray / ArrayBuffer / `number[]`；传字符串或数字会返回
 `{ok:false, errors:[...]}` 而不是抛异常。
- **内存**：整段输入与解码结果都驻留在 wasm 线性内存里（默认上限 4 GiB，但浏览器 tab 实际可用更少）。
 超大文件建议用 `scanMessages()` + 按消息切片懒解码（见上文），或先 `metadata()` 看规模。
- **坐标生成是 O(点数)**：全球 0.25° 场（约 100 万点）`perPoint` 会产生 16 MB 的
 `Float64Array`。只看元数据或只用 `rowsCols` 就能避开。
- **线程**：wasm 下 `GOMAXPROCS=1`，库内部的并行解码退化为串行（结果不变，只是不加速）。
- **不支持的能力与原生构建一致**：5.1 / 5.41 PNG / 5.5x spectral / 5.200 等仍是
 fail-loud（见根 README「已知限制」）。
