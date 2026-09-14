package server

import (
	"path"
	"strings"
)

// staticAssetSegments are the path segments that always hold static assets, so a
// miss under them is a real 404 and never a client-side route.
// Matches build output under any base path, e.g. /adminTfjkdSjdsk/assets/index-<hash>.js.
var staticAssetSegments = map[string]struct{}{
	"assets": {},
}

// staticAssetExtensions are the file extensions of static assets.
//
// A missing file with one of these extensions must be answered with 404:
// answering 200 + the SPA index.html makes the browser refuse the module script
// (MIME type text/html is not a JavaScript module), which shows up as a blank
// page instead of a diagnosable 404.
var staticAssetExtensions = map[string]struct{}{
	// scripts / styles
	".js": {}, ".mjs": {}, ".cjs": {}, ".css": {}, ".map": {},
	// data / documents
	".json": {}, ".txt": {}, ".xml": {}, ".html": {}, ".htm": {},
	".csv": {}, ".pdf": {}, ".webmanifest": {},
	// images
	".ico": {}, ".png": {}, ".jpg": {}, ".jpeg": {}, ".gif": {},
	".svg": {}, ".webp": {}, ".avif": {}, ".bmp": {},
	// fonts
	".woff": {}, ".woff2": {}, ".ttf": {}, ".otf": {}, ".eot": {},
	// media / archives / other
	".wasm": {}, ".mp4": {}, ".webm": {}, ".mp3": {}, ".wav": {},
	".zip": {}, ".gz": {}, ".br": {},
}

// isStaticAssetRequest reports whether p addresses a static asset rather than a
// client-side route.
//
// Only the last path segment is inspected, so history routes which merely contain
// a dot in an earlier segment (such as /v1.2/orders/9) are unaffected.
func isStaticAssetRequest(p string) bool {
	if hasStaticAssetSegment(p) {
		return true
	}

	if _, ok := staticAssetExtensions[strings.ToLower(path.Ext(p))]; ok {
		return true
	}

	return false
}

// hasStaticAssetSegment reports whether any of the path segments is one of the
// static asset directories (e.g. /adminTfjkdSjdsk/assets/index-abc.js).
func hasStaticAssetSegment(p string) bool {
	for _, segment := range strings.Split(p, "/") {
		if _, ok := staticAssetSegments[strings.ToLower(segment)]; ok {
			return true
		}
	}

	return false
}

// shouldFallbackToIndex reports whether a request that matched no file may be
// answered with the SPA index.html:
//
//   - navigation request (Accept: text/html) -> yes, this is the HTML5 history
//     fallback; it is unconditional so that no route name can break it;
//   - non-navigation request for a static asset -> no, answer a real 404;
//   - non-navigation request for anything else (curl, probes) -> yes, unchanged
//     from the previous behavior.
func shouldFallbackToIndex(acceptHTML bool, p string) bool {
	return acceptHTML || !isStaticAssetRequest(p)
}
