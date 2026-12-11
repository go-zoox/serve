package server

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/go-zoox/zoox"
	"github.com/go-zoox/zoox/defaults"
	"github.com/klauspost/compress/zstd"
)

const (
	compressionTestBody = "var payload = 'the quick brown fox jumps over the lazy dog'; // "
	// compressionTestRepeat makes a body large enough to pass the MinSize gate.
	compressionTestRepeat = 400
)

type compressionFixture struct {
	app *zoox.Application
}

// newCompressionFixture mounts one handler per response shape the middleware has
// to classify: a large compressible body, a small one, an already compressed
// media type, a pre-encoded body, an error status, and an unknown length body.
func newCompressionFixture(t *testing.T, cfg *CompressionConfig) *compressionFixture {
	t.Helper()

	app := defaults.Default()
	app.Use(Compression(cfg))

	writeBody := func(ctx *zoox.Context, contentType, body string, setLength bool) {
		ctx.Set(headerContentTypeX, contentType)
		if setLength {
			ctx.Set(headerContentLengthX, strconv.Itoa(len(body)))
		}
		ctx.Status(http.StatusOK)
		ctx.Write([]byte(body))
	}
	largeBody := strings.Repeat(compressionTestBody, compressionTestRepeat)

	app.Get("/large.js", func(ctx *zoox.Context) {
		writeBody(ctx, "application/javascript", largeBody, true)
	})
	app.Get("/small.js", func(ctx *zoox.Context) {
		writeBody(ctx, "application/javascript", "console.log(1)", true)
	})
	app.Get("/image.png", func(ctx *zoox.Context) {
		writeBody(ctx, "image/png", strings.Repeat("\x89PNG\r\n", 4000), true)
	})
	app.Get("/already.gz", func(ctx *zoox.Context) {
		ctx.Set(headerContentEncodingX, "gzip")
		writeBody(ctx, "application/javascript", largeBody, true)
	})
	app.Get("/missing.js", func(ctx *zoox.Context) {
		ctx.String(http.StatusNotFound, "404 Not Found")
	})
	app.Get("/streamed.js", func(ctx *zoox.Context) {
		// No Content-Length: the middleware must not compress because the size
		// gate cannot be applied without buffering.
		writeBody(ctx, "application/javascript", largeBody, false)
	})
	app.Get("/no-transform.js", func(ctx *zoox.Context) {
		ctx.Set(headerCacheControlX, "no-transform")
		writeBody(ctx, "application/javascript", largeBody, true)
	})

	return &compressionFixture{app: app}
}

func (f *compressionFixture) do(t *testing.T, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, path, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	recorder := httptest.NewRecorder()
	f.app.ServeHTTP(recorder, req)

	return recorder
}

func decodeBody(t *testing.T, encoding string, body []byte) []byte {
	t.Helper()

	var reader io.ReadCloser
	var err error

	switch encoding {
	case EncodingGzip:
		reader, err = gzip.NewReader(bytes.NewReader(body))
	case EncodingDeflate:
		reader, err = zlib.NewReader(bytes.NewReader(body))
	case EncodingBrotli:
		reader = io.NopCloser(brotli.NewReader(bytes.NewReader(body)))
	case EncodingZstd:
		var decoder *zstd.Decoder
		decoder, err = zstd.NewReader(bytes.NewReader(body))
		if err == nil {
			defer decoder.Close()
			reader = io.NopCloser(decoder)
		}
	default:
		t.Fatalf("unknown encoding %q", encoding)
	}

	if err != nil {
		t.Fatalf("decode %s: %v", encoding, err)
	}
	defer reader.Close()

	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read decoded %s body: %v", encoding, err)
	}

	return decoded
}

func TestCompressionNegotiatesSupportedEncodings(t *testing.T) {
	fixture := newCompressionFixture(t, nil)
	plainBody := strings.Repeat(compressionTestBody, compressionTestRepeat)

	cases := []struct {
		name           string
		acceptEncoding string
		wantEncoding   string
	}{
		{name: "gzip", acceptEncoding: "gzip", wantEncoding: EncodingGzip},
		{name: "deflate (zlib per RFC 9110)", acceptEncoding: "deflate", wantEncoding: EncodingDeflate},
		{name: "brotli", acceptEncoding: "br", wantEncoding: EncodingBrotli},
		{name: "zstd", acceptEncoding: "zstd", wantEncoding: EncodingZstd},
		{name: "browser header prefers br", acceptEncoding: "gzip, deflate, br, zstd", wantEncoding: EncodingBrotli},
		{name: "q value wins over preference", acceptEncoding: "br;q=0.5, gzip;q=0.9", wantEncoding: EncodingGzip},
		{name: "q=0 removes an encoding", acceptEncoding: "br;q=0, zstd;q=0.8", wantEncoding: EncodingZstd},
		{name: "wildcard accepts server preference", acceptEncoding: "*", wantEncoding: EncodingBrotli},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			recorder := fixture.do(t, "/large.js", map[string]string{headerAcceptEncodingX: tt.acceptEncoding})
			response := recorder.Result()

			if got := response.Header.Get(headerContentEncodingX); got != tt.wantEncoding {
				t.Fatalf("Content-Encoding = %q, want %q", got, tt.wantEncoding)
			}

			if got := response.Header.Get(headerVaryX); !strings.Contains(got, headerAcceptEncodingX) {
				t.Errorf("Vary = %q, want it to contain %q", got, headerAcceptEncodingX)
			}

			if got := response.Header.Get(headerContentLengthX); got != "" {
				t.Errorf("Content-Length = %q, want it dropped for a streamed encoded body", got)
			}

			body, err := io.ReadAll(recorder.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if len(body) >= len(plainBody) {
				t.Errorf("encoded body = %d bytes, want it smaller than the %d plain bytes", len(body), len(plainBody))
			}

			if got := string(decodeBody(t, tt.wantEncoding, body)); got != plainBody {
				t.Errorf("decoded body differs: %d vs %d bytes", len(got), len(plainBody))
			}
		})
	}
}

func TestCompressionSkipsWhenNotWorthIt(t *testing.T) {
	fixture := newCompressionFixture(t, nil)
	plainBody := strings.Repeat(compressionTestBody, compressionTestRepeat)

	cases := []struct {
		name        string
		path        string
		extra       map[string]string
		wantBody    string
		wantStatus  int
		wantEncoded bool
	}{
		{name: "no Accept-Encoding", path: "/large.js", wantBody: plainBody, wantStatus: http.StatusOK},
		{name: "identity only", path: "/large.js", extra: map[string]string{headerAcceptEncodingX: "identity"}, wantBody: plainBody, wantStatus: http.StatusOK},
		{name: "small body", path: "/small.js", extra: map[string]string{headerAcceptEncodingX: "gzip"}, wantBody: "console.log(1)", wantStatus: http.StatusOK},
		{name: "already compressed media type", path: "/image.png", extra: map[string]string{headerAcceptEncodingX: "gzip"}, wantStatus: http.StatusOK},
		{name: "already encoded body", path: "/already.gz", extra: map[string]string{headerAcceptEncodingX: "gzip"}, wantBody: plainBody, wantStatus: http.StatusOK, wantEncoded: true},
		{name: "error status", path: "/missing.js", extra: map[string]string{headerAcceptEncodingX: "gzip"}, wantBody: "404 Not Found", wantStatus: http.StatusNotFound},
		{name: "unknown length", path: "/streamed.js", extra: map[string]string{headerAcceptEncodingX: "gzip"}, wantBody: plainBody, wantStatus: http.StatusOK},
		{name: "no-transform", path: "/no-transform.js", extra: map[string]string{headerAcceptEncodingX: "gzip"}, wantBody: plainBody, wantStatus: http.StatusOK},
		{name: "range request", path: "/large.js", extra: map[string]string{headerAcceptEncodingX: "gzip", headerRangeX: "bytes=0-1023"}, wantBody: plainBody, wantStatus: http.StatusOK},
		{name: "upgrade request", path: "/large.js", extra: map[string]string{headerAcceptEncodingX: "gzip", headerConnectionX: "Upgrade"}, wantBody: plainBody, wantStatus: http.StatusOK},
		{name: "event stream", path: "/large.js", extra: map[string]string{headerAcceptEncodingX: "gzip", headerAcceptX: "text/event-stream"}, wantBody: plainBody, wantStatus: http.StatusOK},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			recorder := fixture.do(t, tt.path, tt.extra)
			response := recorder.Result()

			wantEncoding := ""
			if tt.wantEncoded {
				wantEncoding = EncodingGzip
			}
			if got := response.Header.Get(headerContentEncodingX); got != wantEncoding {
				t.Fatalf("Content-Encoding = %q, want %q", got, wantEncoding)
			}

			if tt.wantStatus != 0 && recorder.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", recorder.Code, tt.wantStatus)
			}

			body, err := io.ReadAll(recorder.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if tt.wantBody != "" && string(body) != tt.wantBody {
				t.Errorf("body = %q, want %q", firstBytes(body, 40), tt.wantBody[:min(len(tt.wantBody), 40)])
			}
		})
	}
}

func TestCompressionDoesNotFallBackToUnconfiguredEncoding(t *testing.T) {
	fixture := newCompressionFixture(t, &CompressionConfig{Encodings: []string{EncodingGzip, EncodingZstd}})

	recorder := fixture.do(t, "/large.js", map[string]string{headerAcceptEncodingX: "br"})
	if got := recorder.Result().Header.Get(headerContentEncodingX); got != "" {
		t.Fatalf("Content-Encoding = %q, want empty: br is not enabled", got)
	}
}

func TestParseCompressionEncodings(t *testing.T) {
	valid := []struct {
		value string
		want  []string
	}{
		{value: "", want: nil},
		{value: "none", want: nil},
		{value: "off", want: nil},
		{value: "auto", want: DefaultCompressionEncodings},
		{value: "all", want: DefaultCompressionEncodings},
		{value: "gzip", want: []string{EncodingGzip}},
		{value: "GZIP, br", want: []string{EncodingGzip, EncodingBrotli}},
		{value: "zstd,deflate,gzip,br", want: []string{EncodingZstd, EncodingDeflate, EncodingGzip, EncodingBrotli}},
	}

	for _, tt := range valid {
		got, err := ParseCompressionEncodings(tt.value)
		if err != nil {
			t.Errorf("ParseCompressionEncodings(%q) error = %v", tt.value, err)
			continue
		}
		if fmt.Sprint(got) != fmt.Sprint(tt.want) {
			t.Errorf("ParseCompressionEncodings(%q) = %v, want %v", tt.value, got, tt.want)
		}
	}

	for _, value := range []string{"gzip, snappy", "lz4", "br;q=1"} {
		if _, err := ParseCompressionEncodings(value); err == nil {
			t.Errorf("ParseCompressionEncodings(%q) error = nil, want an error", value)
		}
	}
}

// TestCompressionServeStaticFiles boots the real server to cover the actual
// static file path: the file server sets Content-Length, the cache middleware
// runs before compression, and http.FileServer's own status handling has to keep
// working (304, Range).
func TestCompressionServeStaticFiles(t *testing.T) {
	dist := t.TempDir()
	assetBody := strings.Repeat(compressionTestBody, 20000)
	writeFile(t, filepath.Join(dist, "app.44547030.js"), assetBody)
	writeFile(t, filepath.Join(dist, "logo.png"), strings.Repeat("\x89PNG\r\n", 5000))
	writeFile(t, filepath.Join(dist, "index.html"), "<!DOCTYPE html><div id=\"root\"></div>")

	port := freePort(t)
	go func() {
		_ = Serve(&Config{
			Port:        int64(port),
			Prefix:      "/",
			Dir:         dist,
			Compression: DefaultCompressionConfig(),
		})
	}()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{
		// DisableCompression keeps Go from adding Accept-Encoding and decoding the
		// response behind the test's back.
		Timeout:   15 * time.Second,
		Transport: &http.Transport{DisableCompression: true},
	}
	waitUntilReady(t, base)

	t.Run("static js is encoded and decodes losslessly", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, base+"/app.44547030.js", nil)
		req.Header.Set(headerAcceptEncodingX, "gzip, deflate, br, zstd")

		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET app.js: %v", err)
		}
		defer response.Body.Close()

		encoding := response.Header.Get(headerContentEncodingX)
		if encoding != EncodingBrotli {
			t.Fatalf("Content-Encoding = %q, want br", encoding)
		}

		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if len(body) >= len(assetBody) {
			t.Errorf("encoded body = %d bytes, want smaller than %d", len(body), len(assetBody))
		}
		if got := string(decodeBody(t, encoding, body)); got != assetBody {
			t.Errorf("decoded body differs from the asset (%d vs %d bytes)", len(got), len(assetBody))
		}
	})

	t.Run("image is not encoded", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, base+"/logo.png", nil)
		req.Header.Set(headerAcceptEncodingX, "gzip, br, zstd")

		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET logo.png: %v", err)
		}
		defer response.Body.Close()

		if encoding := response.Header.Get(headerContentEncodingX); encoding != "" {
			t.Errorf("Content-Encoding = %q, want none for image/png", encoding)
		}
	})

	t.Run("conditional request still revalidates", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, base+"/index.html", nil)
		req.Header.Set(headerAcceptEncodingX, "gzip, br")
		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET index.html: %v", err)
		}
		lastModified := response.Header.Get("Last-Modified")
		response.Body.Close()

		req, _ = http.NewRequest(http.MethodGet, base+"/index.html", nil)
		req.Header.Set(headerAcceptEncodingX, "gzip, br")
		req.Header.Set("If-Modified-Since", lastModified)
		response, err = client.Do(req)
		if err != nil {
			t.Fatalf("conditional GET index.html: %v", err)
		}
		defer response.Body.Close()

		if response.StatusCode != http.StatusNotModified {
			t.Errorf("status = %d, want 304", response.StatusCode)
		}
	})

	t.Run("range request is not encoded", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, base+"/app.44547030.js", nil)
		req.Header.Set(headerAcceptEncodingX, "gzip, br")
		req.Header.Set("Range", "bytes=0-99")

		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("range GET app.js: %v", err)
		}
		defer response.Body.Close()

		if response.StatusCode != http.StatusPartialContent {
			t.Fatalf("status = %d, want 206", response.StatusCode)
		}
		if encoding := response.Header.Get(headerContentEncodingX); encoding != "" {
			t.Errorf("Content-Encoding = %q, want none for a range response", encoding)
		}
		body, _ := io.ReadAll(response.Body)
		if len(body) != 100 {
			t.Errorf("range body = %d bytes, want 100", len(body))
		}
	})
}

func firstBytes(data []byte, limit int) string {
	if len(data) > limit {
		data = data[:limit]
	}
	return string(data)
}
