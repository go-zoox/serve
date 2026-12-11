# SPA 托管行为契约

> TL;DR — `serve` hosts SPAs with an HTML5 browser history fallback: every
> navigation (`Accept: text/html`) is answered with `index.html`, a missing static
> asset (`/assets/**`, `*.js`, `*.css`, `*.png`, `*.jpeg`, …) is answered with a
> real `404`, the SPA document carries `Cache-Control: no-cache` and content-hashed
> build output `Cache-Control: public, max-age=31536000, immutable`.

适用镜像：`whatwewant/serve:v1`（内网镜像 `registry.ys.zcorky.com/whatwewant/serve:v1`）。
使用方：mp-admin（`/adminTfjkdSjdsk`）、mp H5、eunomia-frontend 等前端构建产物。

---

## 1. 为什么需要这份契约

前端构建产物有两个事实：

1. **文件名带内容 hash**：Vite 产出 `assets/index-BKwDZG2i.js`、`assets/index-CQzWhgwy.css`，umi 产出 `umi.3a4b5c6d.js`。**每次发版名字都会变，旧文件随镜像一起消失。**
2. **SPA 使用 HTML5 browser history**：eunomia-frontend（umi 2 未配置 history，默认 browserHistory）的 `/xxx/detail/:id` 深链、刷新、收藏、分享链接都由服务器直接响应；mp-admin 用 hash 路由，但"刷新文档"这一步同样依赖这份契约。

于是"资源不存在时回退到 index.html"这件事会变成线上事故：

```
GET /adminTfjkdSjdsk/assets/index-OLD.js      ← 旧 index.html 仍在浏览器缓存里
200 OK  Content-Type: text/html                ← 旧行为：回 index.html
```
浏览器拒绝执行：

```
Failed to load module script: Expected a JavaScript module script but the server
responded with a MIME type of "text/html"
```
→ **白屏**，而且状态码是 200（不是 404），没有任何机制会自愈，只能强刷 / 清缓存。这就是"mp-admin 经常出现缓存问题"的直接原因。

修好之后，同一个请求是 `404 Not Found`，问题立刻可见、可诊断，而不是静默失败。
配合下面的缓存策略，浏览器也不会再长期拿着旧文档。

---

## 2. 请求判定：三条规则

只有当请求**没有命中磁盘上的真实文件**时，才会走到 fallback（`app.Fallback`）：

| # | 条件 | 响应 | 说明 |
|---|---|---|---|
| ① | **导航请求**：`Accept` 含 `text/html`（地址栏、刷新、收藏、链接、爬虫、微信 webview） | `200` + `index.html` | **HTML5 history fallback，无条件生效**——任何路由名（含 `/files/report.pdf`、`/assets/list`）都不会被 404 |
| ② | 非导航 + 资源型路径：路径段含 `assets`，或末段扩展名在静态白名单内（`js mjs cjs css map json txt xml html htm csv pdf webmanifest ico png jpg jpeg gif svg webp avif bmp woff woff2 ttf otf eot wasm mp4 webm mp3 wav zip gz br`） | **`404`** + `404 Not Found` | 脚本 / 样式 / 图片 / 字体 / fetch 从不带 `text/html`，所以与 ① 天然互斥 |
| ③ | 其它：非导航 + 无扩展名 | `200` + `index.html` | 与历史行为完全一致（`curl /任意路径`、探针不受影响） |

判定只看**最后一段**扩展名，所以 `/v1.2/orders/9`、`/user/john.doe` 这类"含点但不像文件"的路由仍然走 ①。

判定对挂载拓扑不敏感：无论 `--prefix /` 还是 `--prefix /adminTfjkdSjdsk`，也无论 base path 是被 serve 处理还是被 ingress 剥掉，规则一致。

**为什么不用"只按 Accept 判定"**：那样 `curl /healthz`、k8s 探针（`Accept: */*`）访问不存在的路径会从 200 变 404，可能直接把探针判死。规则 ③ 刻意保留了这个行为。（zoox 内置 `/health` 由中间件直接返回 `OK`，任何策略下都安全。）

---

## 3. 缓存策略

| 请求 | `Cache-Control` | 理由 |
|---|---|---|
| HTML 文档：`/`、`/xxx/`、`*.html` | `no-cache` | 每次导航都协商；文件没变时文件服务返回 **304**（成本极低），发版后立刻拿到新文档 |
| 带内容 hash 的构建产物：`assets/index-BKwDZG2i.js`、`umi.3a4b5c6d.js` | `public, max-age=31536000, immutable` | 内容寻址，URL 变了内容才变 |
| 其它稳定文件名：`favicon.ico`、`logo.png`、`manifest.json`、`element-plus.js` | 不加头 | 保持原有行为；**故意保守** |

"带 hash"的判定：文件名按 `.`、`-`、`_` 切分，任一段满足"≥8 位字母数字"且

- 含数字 → 视为 hash（`index-BKwDZG2i.js`、`umi.3a4b5c6d.js`），或
- 位于 `assets` 目录段下（Vite 的 base64 hash 可能不含数字，如 `assets/index-CQzWhgwy.css`）。

**为什么这么保守**：把稳定文件名误判成 `immutable`，会把旧文件在浏览器里钉死一年——那正是本契约要消灭的问题，比"少缓存一个文件"严重得多。所以 `element-plus.js`、`FontAwesome.otf`、`assets/logo.png` 一律不加头。

两个实现细节：

- 缓存头**只对真实存在的文件**设置（先做一次与 `RouterGroup.Static` 相同的路径解析 + 存在性检查）。否则缺失资源的 404 会带上 `immutable`，被缓存一年——灾难。
- 中间件注册在 `app.Static` **之前**：`Application` 内嵌 `*RouterGroup`，`app.Use`/`app.Static` 落在同一个 root group 的中间件切片上，按注册顺序执行，所以头一定在响应体写出之前设置。

---

### 3.1 压缩（`Accept-Encoding` 协商）

`serve` 默认对可压缩响应做流式压缩，不缓冲整包（10 MB 资源也不进进程堆）。

| 项 | 口径 |
|---|---|
| 支持的编码 | `br`、`zstd`、`gzip`、`deflate`（`deflate` = zlib 包装，RFC 9110） |
| 选择规则 | 客户端 `q` 值优先；平手按服务端偏好 `br > zstd > gzip > deflate`（浏览器四个都是 `q=1`） |
| 触发条件 | `GET`、状态 `200`、无已存在的 `Content-Encoding`、无 `Cache-Control: no-transform`、无 `Range`、非 WebSocket/SSE、`Content-Type` 可压（`text/*`、js、json、xml、svg、wasm 等）、`Content-Length` ≥ `--compression-min-size`（默认 1024） |
| 响应形态 | 去掉 `Content-Length`，`Transfer-Encoding: chunked`（HTTP/1.1）或 h2 分帧；追加 `Vary: Accept-Encoding`；编码器用 `sync.Pool` 复用 |
| 关闭方式 | `--compression none`（或 `off`），或只保留部分编码：`--compression gzip` |

实测（同机、真实 11.6 MB SPA 主包、编码器预热后）：

| 编码 | 线上字节 | 比例 | 服务端耗时 |
|---|---|---|---|
| identity | 11,646,566 | 1.000 | 17 ms |
| gzip | 3,151,408 | 0.271 | 204 ms |
| deflate | 3,151,396 | 0.271 | 204 ms |
| br | 2,861,446 | 0.246 | 191 ms |
| zstd | 2,957,776 | 0.254 | 45 ms |

线上验证：

```bash
curl -sD - -o /dev/null -H 'Accept-Encoding: br'     "$BASE/umi.44547030.js"   # Content-Encoding: br
curl -sD - -o /dev/null -H 'Accept-Encoding: gzip'   "$BASE/umi.44547030.js"   # Content-Encoding: gzip
curl -sD - -o /dev/null -H 'Accept-Encoding: identity' "$BASE/umi.44547030.js" # 无 Content-Encoding
curl -sD - -o /dev/null -H 'Accept-Encoding: br' -H 'Range: bytes=0-99' "$BASE/umi.44547030.js"  # 206 且不压缩
```

---

## 4. 部署

镜像默认值（与历史上 entrypoint.sh 的行为一致）：

| 变量 | 默认 | 说明 |
|---|---|---|
| `DIR` | `/var/www/html` | 文档根目录（镜像内 `ENV DIR`，运行时可用环境变量覆盖） |
| `PORT` | `8080` | 监听端口 |
| `PREFIX` | `/` | 挂载前缀，例如 `/adminTfjkdSjdsk` |

```dockerfile
FROM registry.ys.zcorky.com/whatwewant/serve:v1
COPY --from=build /build/dist /var/www/html
```

- 改动**必须重新构建镜像并重新部署**才生效（镜像是编译好的二进制，换 dist 文件没用）。
- 前端不需要做任何改动；契约对 Vite / umi / 其它打包器都成立。

---

## 5. 如何验证

### 5.1 本地端到端（fixture，无需部署）

```bash
GOWORK=off go test ./server/ -v
```
覆盖：HTML5 history fallback 的 9 种路由形态、静态命中、8 种缺失资源必须是 404、非导航无扩展名不回归、`no-cache` + `If-Modified-Since` → 304；并以 `--prefix /` 与 `--prefix /adminTfjkdSjdsk` 两种拓扑各跑一遍。

### 5.2 线上验证（发版前后各跑一次）

```bash
SERVE_E2E_BASE_URL=https://mp-test.yss.yestargroup.com/adminTfjkdSjdsk \
  GOWORK=off go test ./server/ -run Deployment -v
```
断言：深链返回文档（`200` + `text/html` + `no-cache`）；`/assets/__serve_e2e_missing__.js` 与 `__serve_e2e_missing__.png` 返回 `404`（**旧镜像上会失败**，这正说明它没修）。

### 5.3 手工 curl

```bash
BASE=https://mp-test.yss.yestargroup.com/adminTfjkdSjdsk
A='text/html,application/xhtml+xml,*/*;q=0.8'   # 浏览器导航
R='*/*'                                          # 脚本/图片/fetch

curl -sD - -o /dev/null -H "Accept: $A" "$BASE/order/detail/9"        # 200 text/html, no-cache
curl -sD - -o /dev/null -H "Accept: $R" "$BASE/assets/index-OLD.js"   # 404（旧镜像上是 200 text/html）
curl -sD - -o /dev/null -H "Accept: $R" "$BASE/img/missing.png"       # 404
curl -sD - -o /dev/null -H "Accept: $R" "$BASE/assets/index-BKwDZG2i.js"  # 200 + immutable
```

---

## 6. 已知边界

- **导航到不存在的图片**（地址栏手输 `.../a.png`）会拿到 SPA 文档而不是 404 —— 与 nginx 经典 `try_files $uri /index.html` 一致，这是"history fallback 无条件"的代价。
- **不带 hash 的稳定文件名不加缓存头**，沿用浏览器启发式缓存（见第 3 节的保守取舍）。
- **fallback 提供的文档没有 `Last-Modified`/`ETag`**（启动时读入内存的快照），深链导航每次会重新下载几 KB 的 HTML；由 `/`、`/index.html` 这类真实文件命中的 304 覆盖常规场景。
- **`fs_mode: embed` 模式**：静态文件在内存 FS 中，存在性检查不适用，因此不参与缓存策略；由 fallback 提供的文档仍带 `no-cache`。当前所有部署都用 `DIR` 模式，不受影响。
- **`/health`** 由 zoox 中间件直接返回 `OK`，不经过本契约；探针请使用它。
- 404 响应体是纯文本 `404 Not Found`；若 ingress 配置了错误页，最终呈现以 ingress 为准。
