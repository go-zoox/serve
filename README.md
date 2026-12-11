# serve

Lightweight, high performance HTTP server for frontends: static files, SPA
fallback and reverse proxy in one binary.

Published as `whatwewant/serve:v1` (`registry.ys.zcorky.com/whatwewant/serve:v1`).

## Usage

```bash
serve -p 8080 -d /var/www/html --prefix /
```

| Flag | Env | Default | Description |
|---|---|---|---|
| `-p, --port` | `PORT` | `8080` | Port to listen on |
| `-d, --dir` | `DIR` | current directory (`/var/www/html` in the image) | Directory to serve |
| `--prefix` | `PREFIX` | `/` | Path prefix to serve under |
| `--enable-gzip` | `ENABLE_GZIP` | `false` | Legacy switch: same as `--compression gzip` |
| `--compression` | `COMPRESSION` | `auto` | Encodings to negotiate: `auto`/`all` (br,zstd,gzip,deflate), a comma list, or `none`/`off` |
| `--compression-min-size` | `COMPRESSION_MIN_SIZE` | `1024` | Do not compress bodies smaller than this (requires a known `Content-Length`) |
| `--compression-level` | `COMPRESSION_LEVEL` | `0` | Override the level; `0` keeps the per encoding default (gzip/zlib 6, br 4, zstd 3) |
| `--basic-auth` | `BASIC_AUTH` | | `user:pass,user2:pass2` |
| `--api` | `API` | | Proxy `/api` (see `--api-path`) to a backend |
| `--api-path` | `API_PATH` | `/api` | Prefix of the proxied API |
| `--rewrite-api-path` | `REWRITE_API_PATH` | `false` | Strip the API prefix before proxying |

Docker:

```dockerfile
FROM registry.ys.zcorky.com/whatwewant/serve:v1
COPY --from=build /build/dist /var/www/html
```

## SPA behaviour

`serve` is built for single page applications, in particular for ones using the
HTML5 browser history API:

- **Browser history fallback** — any navigation (`Accept: text/html`) is answered
  with `index.html`, whatever the route looks like, so deep links survive reloads.
- **Missing static assets are a real 404** — `/assets/**`, `*.js`, `*.css`,
  `*.png`, `*.jpeg`, … never fall back to the document. Answering a module script
  with `200 text/html` makes browsers refuse it and shows a blank page.
- **Cache policy** — the SPA document is served with `Cache-Control: no-cache`
  (revalidated on every navigation, `304` while unchanged), content-hashed build
  output with `Cache-Control: public, max-age=31536000, immutable`.
- `/health` returns `OK` for probes.

Read [docs/spa-hosting.md](docs/spa-hosting.md) for the exact rules, the rationale
and how to verify a deployment.

## Compression

`serve` negotiates `Accept-Encoding` per request and streams one of **br
(brotli), zstd, gzip, deflate** — no buffering, so a 10 MB asset never enters
the process heap. The client's `q` values win; ties keep the server preference
`br > zstd > gzip > deflate` (browsers send all of them at `q=1`).

Enabled by default (`--compression auto`). It is skipped when it would be
useless or unsafe: non-`GET` requests, a status other than `200` (no `206`, no
`304`), a body that is already encoded, `Cache-Control: no-transform`, a `Range`
request, WebSocket upgrades, `Accept: text/event-stream`, a media type that is
already compressed (images, videos, fonts, archives), or a `Content-Length`
smaller than `--compression-min-size` (or unknown — streaming responses stay
untouched).

Measured against a real 11.6 MB minified SPA bundle on a 28 core machine
(same asset, warm encoder pool):

| Encoding | Wire bytes | Ratio | Server CPU |
|---|---|---|---|
| identity | 11,646,566 | 1.000 | 17 ms |
| gzip | 3,151,408 | 0.271 | 204 ms |
| deflate | 3,151,396 | 0.271 | 204 ms |
| br | 2,861,446 | 0.246 | 191 ms |
| zstd | 2,957,776 | 0.254 | 45 ms |

`br` gives the best ratio, `zstd` is ~4x cheaper in CPU (useful when the
endpoint is CPU bound), and browsers that do not support them fall back through
the same `Accept-Encoding` negotiation. The trade-off is CPU per request: for
immutable build output consider precompressing at build time (see
`docs/spa-hosting.md` §3.1).

## Development

```bash
GOWORK=off go build ./...
GOWORK=off go vet ./...
GOWORK=off go test ./server/ -v      # end to end tests over real HTTP
```

`GOWORK=off` is needed when the checkout lives inside the `go-zoox` workspace,
which does not list this module.
