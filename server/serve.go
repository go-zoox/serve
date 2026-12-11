package server

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	gofs "io/fs"
	"net"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/go-zoox/debug"
	"github.com/go-zoox/fs"
	"github.com/go-zoox/logger"
	"github.com/go-zoox/proxy"
	"github.com/go-zoox/proxy/utils/rewriter"
	"github.com/go-zoox/serve"
	"github.com/go-zoox/zoox"
	defaults "github.com/go-zoox/zoox/defaults"
	"github.com/go-zoox/zoox/middleware"
)

func getInternalIPs() []string {
	var ips []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ips
	}
	for _, addr := range addrs {
		if ipnet, ok := addr.(*net.IPNet); ok && !ipnet.IP.IsLoopback() && ipnet.IP.To4() != nil {
			ips = append(ips, ipnet.IP.String())
		}
	}
	return ips
}

func printServerInfo(port int64, ips []string) {
	localURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	lines := []string{
		"  Serving!",
		fmt.Sprintf("  Local:    %s", localURL),
	}
	for _, ip := range ips {
		lines = append(lines, fmt.Sprintf("  Network:  http://%s:%d", ip, port))
	}

	maxLen := 0
	for _, line := range lines {
		if len(line) > maxLen {
			maxLen = len(line)
		}
	}

	pad := func(s string) string {
		return s + strings.Repeat(" ", maxLen-len(s))
	}

	boxWidth := maxLen + 2
	border := strings.Repeat("─", boxWidth)

	fmt.Println()
	fmt.Printf("  ┌%s┐\n", border)
	fmt.Printf("  │ %s │\n", pad(""))
	fmt.Printf("  │ %s │\n", pad(lines[0]))
	fmt.Printf("  │ %s │\n", pad(""))
	for _, line := range lines[1:] {
		fmt.Printf("  │ %s │\n", pad(line))
	}
	fmt.Printf("  │ %s │\n", pad(""))
	fmt.Printf("  └%s┘\n", border)
	fmt.Println()
}

// Config is the configuration of the server.
type Config struct {
	Port   int64  `yaml:"port"`
	Prefix string `yaml:"prefix"`
	Dir    string `yaml:"dir"`
	FSMode string `yaml:"fs_mode"` // default: system, optional: system | embed
	//
	EmbedFS *embed.FS
	//
	Proxy Proxy `yaml:"proxy"`
	// Basic Auth Users Map
	BasicAuth map[string]string `yaml:"basic_auth"`
	//
	// EnableGzip keeps the historical gzip switch working. Prefer Compression,
	// which can negotiate br, zstd, gzip and deflate.
	EnableGzip bool
	// Compression negotiates Accept-Encoding and compresses eligible responses.
	// When set it takes precedence over EnableGzip.
	Compression *CompressionConfig
	//
	Middlewares []zoox.Middleware
	//
	Api              string
	ApiPath          string
	IsApiPathRewrite bool
}

// Proxy is the proxy configuration.
type Proxy struct {
	// Rewrites Example:
	//	[
	//		{
	//			regexp: "^/api",
	//			rewrite: []{
	//				target: "http://backend:8080",
	//				rewrites: []{
	//					from: "^/api/(.*)$",
	//					to: "/$1",
	//				}
	//			},
	//		},
	//	]
	Rewrites ProxyGroupRewrites `yaml:"rewrites"`

	// Dynamic Example:
	Dynamic func(ctx *zoox.Context) ProxyGroupRewrites
}

// ProxyGroupRewrites is the proxy group configuration.
type ProxyGroupRewrites = middleware.ProxyGroupRewrites

// ProxyRewrite is the proxy rewrite configuration.
type ProxyRewrite = middleware.ProxyRewrite

// ProxyRewriters is the proxy rewriters.
type ProxyRewriters = rewriter.Rewriters

// Serve starts the server.
func Serve(cfg *Config) error {
	if debug.IsDebugMode() {
		j, _ := json.MarshalIndent(cfg, "", "  ")
		logger.Info("%s", string(j))
	}

	app := defaults.Default()

	app.SetBanner(fmt.Sprintf(`
  _____       _______  ___    ____                
 / ___/__    /  _/ _ \/ _ \  / __/__ _____  _____ 
/ (_ / _ \  _/ // // / ___/ _\ \/ -_) __/ |/ / -_)
\___/\___/ /___/____/_/    /___/\__/_/  |___/\__/  v%s

Lightweight, high performance HTTP Server for Frontend
	also support proxy and static file server.
____________________________________O/_______
                                    O\
`, serve.Version))

	// app.Config.HTTPSPort = 8443
	// app.Config.TLSCertFile = "/opt/data/plugins/local-https/domain/localhost/server.crt"
	// app.Config.TLSKeyFile = "/opt/data/plugins/local-https/domain/localhost/server.key"

	// app.Config.LogLevel = "info"

	if cfg.Compression != nil {
		app.Use(Compression(cfg.Compression))
	} else if cfg.EnableGzip {
		// Historical switch: gzip only, but through the negotiating middleware so
		// small bodies, already compressed assets and Range requests are skipped.
		app.Use(Compression(&CompressionConfig{Encodings: []string{EncodingGzip}}))
	}

	if len(cfg.BasicAuth) > 0 {
		app.Use(middleware.BasicAuth("go-zoox/serve", cfg.BasicAuth))
	}

	if cfg.Middlewares != nil {
		app.Use(cfg.Middlewares...)
	}

	if cfg.Proxy.Dynamic != nil {
		app.Use(func(ctx *zoox.Context) {
			rewrites := cfg.Proxy.Dynamic(ctx)

			for _, group := range rewrites {
				if matched, err := regexp.MatchString(group.RegExp, ctx.Path); err == nil && matched {
					// @BUG: this is not working
					p := proxy.NewSingleHost(group.Rewrite.Target, &proxy.SingleHostConfig{
						Rewrites: group.Rewrite.Rewrites,
						// ChangeOrigin: true,
					})

					p.ServeHTTP(ctx.Writer, ctx.Request)
					return
				}
			}

			ctx.Next()
		})
	}

	if cfg.Proxy.Rewrites != nil {
		app.Use(middleware.ProxyGroups(&middleware.ProxyGroupsConfig{
			Rewrites: cfg.Proxy.Rewrites,
		}))
	}

	if cfg.Api != "" {
		to := fmt.Sprintf("%s/$1", cfg.ApiPath)
		if cfg.IsApiPathRewrite {
			to = "/$1"
		}

		app.Proxy(cfg.ApiPath, cfg.Api, func(cfgX *zoox.ProxyConfig) {
			cfgX.Rewrites = ProxyRewriters{
				{
					From: fmt.Sprintf("%s/(.*)", cfg.ApiPath),
					To:   to,
				},
			}

			cfgX.OnRequest = func(req *http.Request) error {
				return nil
			}
		})
	}

	if cfg.FSMode == "embed" {
		if cfg.EmbedFS == nil {
			panic("fs_mode is embed, but EmbedFS is nil")
		}

		if cfg.Dir == "" {
			panic("dir is required, but empty")
		}

		if cfg.Dir[0] == '/' {
			panic("dir must be relative path in embed mode")
		}

		subFS, _ := gofs.Sub(cfg.EmbedFS, cfg.Dir)

		app.StaticFS(cfg.Prefix, http.FS(subFS))

		if f, err := subFS.Open("index.html"); err == nil {
			if bytes, err := io.ReadAll(f); err == nil {
				app.Fallback(func(ctx *zoox.Context) {
					if !shouldFallbackToIndex(ctx.AcceptHTML(), ctx.Path) {
						ctx.String(http.StatusNotFound, "404 Not Found")
						return
					}

					// The SPA document is never cached, no matter how it is served.
					ctx.Set(headerCacheControl, noCache)
					ctx.Status(200)
					ctx.Write(bytes)
				})
			}
		}
	} else {
		// Cache headers for real files served by the file server, registered before
		// Static so they are set before any body is written.
		app.Use(staticCacheMiddleware(cfg.Prefix, cfg.Dir))

		app.Static(cfg.Prefix, cfg.Dir)

		if indexHTML, err := fs.ReadFileAsString(path.Join(cfg.Dir, "index.html")); err == nil {
			app.Fallback(func(ctx *zoox.Context) {
				if !shouldFallbackToIndex(ctx.AcceptHTML(), ctx.Path) {
					ctx.String(http.StatusNotFound, "404 Not Found")
					return
				}

				// The SPA document is never cached, no matter how it is served.
				ctx.Set(headerCacheControl, noCache)
				ctx.String(200, indexHTML)
			})
		}
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- app.Run(fmt.Sprintf(":%d", cfg.Port))
	}()

	addr := fmt.Sprintf(":%d", cfg.Port)
	for i := 0; i < 100; i++ {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	ips := getInternalIPs()
	printServerInfo(cfg.Port, ips)

	return <-errCh
}
