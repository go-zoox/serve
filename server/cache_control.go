package server

import (
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/go-zoox/fs"
	"github.com/go-zoox/zoox"
)

// headerCacheControl is the response header this policy controls. Kept local so
// the package does not need another dependency.
const headerCacheControl = "Cache-Control"

const (
	// noCache makes the browser revalidate the SPA document on every navigation.
	// Revalidation is cheap: the file server answers 304 while the file is
	// unchanged, and a fresh 200 as soon as a new build replaces it.
	noCache = "no-cache"
	// immutableMaxAge is the usual one year for content-addressed build output.
	immutableMaxAge = 31536000
)

// cacheControlFor returns the Cache-Control value for a static request path:
//
//	HTML document (index.html, any .html, or a directory request) -> no-cache
//	content-hashed build output                                    -> public, max-age=31536000, immutable
//	anything else                                                  -> "" (header left unset)
//
// The policy exists because a stale SPA document is worse than a slow one: it
// keeps asking for asset file names of a previous build, which no longer exist.
func cacheControlFor(p string) string {
	if isHTMLPath(p) {
		return noCache
	}

	if isContentHashedPath(p) {
		return fmt.Sprintf("public, max-age=%d, immutable", immutableMaxAge)
	}

	return ""
}

// isHTMLPath reports whether p resolves to an HTML document: an explicit .html
// request, or a directory request, which the file server answers with index.html.
func isHTMLPath(p string) bool {
	if p == "" || strings.HasSuffix(p, "/") {
		return true
	}

	switch strings.ToLower(path.Ext(p)) {
	case ".html", ".htm":
		return true
	}

	return false
}

// isContentHashedPath reports whether p carries a content hash and therefore may
// be cached forever, e.g. assets/index-BKwDZG2i.js (Vite) or umi.3a4b5c6d.js (umi).
//
// A name token is hash-like when it has at least 8 alphanumeric characters and
// either contains a digit (anywhere), or sits under a static asset directory such
// as /assets/ (Vite emits base64 hashes which can be digit free, like
// assets/index-CQzWhgwy.css, but only writes build output into that directory).
//
// The check is deliberately conservative: marking a stable file name as immutable
// would pin a stale copy in browsers for a year, which is worse than not caching
// it at all.
func isContentHashedPath(p string) bool {
	name := strings.TrimSuffix(path.Base(p), path.Ext(p))
	underAssetDir := hasStaticAssetSegment(p)
	hasLongToken := false

	for _, token := range strings.FieldsFunc(name, func(r rune) bool {
		return r == '.' || r == '-' || r == '_'
	}) {
		if len(token) < 8 || !isAlphanumeric(token) {
			continue
		}

		hasLongToken = true

		if containsDigit(token) {
			return true
		}
	}

	return underAssetDir && hasLongToken
}

func isAlphanumeric(v string) bool {
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		default:
			return false
		}
	}

	return true
}

func containsDigit(v string) bool {
	for _, r := range v {
		if r >= '0' && r <= '9' {
			return true
		}
	}

	return false
}

// staticCacheMiddleware applies cacheControlFor to files that are really served
// from rootDir.
//
// The file check matters: without it a 404 for a missing asset would be answered
// with "immutable" and could be cached for a year, which is exactly the stale
// build failure this policy is meant to remove. The path resolution mirrors the
// one used by zoox RouterGroup.Static.
//
// Register it before Static so the header is set before any body is written.
func staticCacheMiddleware(prefix, rootDir string) zoox.Middleware {
	absolutePath := path.Join("/", prefix)

	return func(ctx *zoox.Context) {
		if ctx.Method != http.MethodGet && ctx.Method != http.MethodHead {
			ctx.Next()
			return
		}

		if !strings.HasPrefix(ctx.Path, absolutePath) {
			ctx.Next()
			return
		}

		if !fs.IsExist(path.Join(rootDir, ctx.Path[len(absolutePath):])) {
			ctx.Next()
			return
		}

		if cacheControl := cacheControlFor(ctx.Path); cacheControl != "" {
			ctx.Set(headerCacheControl, cacheControl)
		}

		ctx.Next()
	}
}
