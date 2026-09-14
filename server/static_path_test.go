package server

import "testing"

func TestIsStaticAssetRequest(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		// static assets
		{"/assets/index-BKwDZG2i.js", true},
		{"/adminTfjkdSjdsk/assets/index-BKwDZG2i.js", true},
		{"/assets/index-BKwDZG2i.JS", true},
		{"/css/app.css", true},
		{"/img/a.png", true},
		{"/img/a.jpeg", true},
		{"/img/a.jpg", true},
		{"/favicon.ico", true},
		{"/fonts/a.woff2", true},
		{"/assets", true},
		{"/assets/", true},

		// client-side routes must keep their SPA fallback
		{"/", false},
		{"/order/detail/9", false},
		{"/v1.2/orders/9", false},
		{"/user/john.doe", false},
		{"/myassets/list", false},
		{"/files/report.unknownext", false},
	}

	for _, tt := range tests {
		if got := isStaticAssetRequest(tt.path); got != tt.want {
			t.Errorf("isStaticAssetRequest(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestShouldFallbackToIndex(t *testing.T) {
	tests := []struct {
		name       string
		acceptHTML bool
		path       string
		want       bool
	}{
		// HTML5 history fallback: every navigation gets the SPA, unconditionally
		{"navigation to plain route", true, "/order/detail/9", true},
		{"navigation to dotted route", true, "/v1.2/orders/9", true},
		{"navigation to route ending with asset extension", true, "/files/report.pdf", true},
		{"navigation under assets segment", true, "/assets/list", true},
		{"navigation to a missing asset", true, "/assets/index-OLD.js", true},

		// missing static assets must be a real 404
		{"subresource misses js", false, "/assets/index-OLD.js", false},
		{"subresource misses css", false, "/css/missing.css", false},
		{"subresource misses png", false, "/img/missing.png", false},
		{"subresource misses jpeg", false, "/img/missing.jpeg", false},

		// non-navigation, non-asset requests keep the previous behavior
		{"probe misses", false, "/healthz", true},
		{"curl misses", false, "/some/missing/route", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldFallbackToIndex(tt.acceptHTML, tt.path); got != tt.want {
				t.Errorf("shouldFallbackToIndex(%v, %q) = %v, want %v", tt.acceptHTML, tt.path, got, tt.want)
			}
		})
	}
}

func TestCacheControlFor(t *testing.T) {
	immutable := "public, max-age=31536000, immutable"

	tests := []struct {
		path string
		want string
	}{
		// the SPA document must be revalidated on every navigation
		{"/", noCache},
		{"/adminTfjkdSjdsk/", noCache},
		{"/index.html", noCache},
		{"/adminTfjkdSjdsk/index.html", noCache},
		{"/404.html", noCache},

		// content hashed build output may be cached forever
		{"/assets/index-BKwDZG2i.js", immutable},
		{"/adminTfjkdSjdsk/assets/index-BKwDZG2i.js", immutable},
		{"/assets/index-CQzWhgwy.css", immutable}, // digit free hash, but under /assets/
		{"/assets/index-DXfuiDc5.js", immutable},
		{"/umi.3a4b5c6d.js", immutable}, // umi style hash at the root
		{"/vendors.7f8e9a0b.async.js", immutable},

		// stable names keep the previous behavior (header left unset)
		{"/favicon.ico", ""},
		{"/logo.png", ""},
		{"/manifest.json", ""},
		{"/assets/logo.png", ""}, // public/ files may live in an assets folder
		{"/element-plus.js", ""}, // word, not a hash
		{"/FontAwesome.otf", ""}, // camel case word, not a hash
		{"/users/123", ""},
		{"/v1.2/orders", ""},
	}

	for _, tt := range tests {
		if got := cacheControlFor(tt.path); got != tt.want {
			t.Errorf("cacheControlFor(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}
