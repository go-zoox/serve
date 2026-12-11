package server

import (
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
	"github.com/go-zoox/zoox"
	"github.com/klauspost/compress/zstd"
)

// Response headers involved in content negotiation.
const (
	headerAcceptEncodingX  = "Accept-Encoding"
	headerContentEncodingX = "Content-Encoding"
	headerContentLengthX   = "Content-Length"
	headerContentTypeX     = "Content-Type"
	headerVaryX            = "Vary"
	headerRangeX           = "Range"
	headerConnectionX      = "Connection"
	headerUpgradeX         = "Upgrade"
	headerAcceptX          = "Accept"
	headerCacheControlX    = "Cache-Control"
)

// Supported content encodings.
const (
	EncodingGzip    = "gzip"
	EncodingDeflate = "deflate" // HTTP deflate is zlib wrapped (RFC 9110 §8.4.1.2).
	EncodingBrotli  = "br"
	EncodingZstd    = "zstd"
)

// DefaultCompressionMinSize is the smallest response worth compressing. Below
// this size the framing overhead usually cancels the saving.
const DefaultCompressionMinSize = 1024

// DefaultCompressionEncodings is the server preference order. The client's
// Accept-Encoding q values win; the order only breaks ties between encodings the
// client rates equally, and browsers list all of them at q=1.
var DefaultCompressionEncodings = []string{EncodingBrotli, EncodingZstd, EncodingGzip, EncodingDeflate}

// CompressionConfig configures the compression middleware.
type CompressionConfig struct {
	// Encodings is the server preference order, a subset of br, zstd, gzip, deflate.
	Encodings []string
	// MinSize skips bodies smaller than this (based on Content-Length). 0 means
	// DefaultCompressionMinSize.
	MinSize int
	// Level overrides the per-encoding default compression level. 0 means the
	// per-encoding default (gzip/zlib 6, br 4, zstd 3).
	Level int
}

// DefaultCompressionConfig returns the configuration a server uses when it
// enables all four encodings with the default size gate and levels.
func DefaultCompressionConfig() *CompressionConfig {
	return &CompressionConfig{
		Encodings: append([]string{}, DefaultCompressionEncodings...),
		MinSize:   DefaultCompressionMinSize,
	}
}

func normalizeCompressionConfig(cfg *CompressionConfig) *CompressionConfig {
	out := &CompressionConfig{}
	if cfg != nil {
		*out = *cfg
	}
	if len(out.Encodings) == 0 {
		out.Encodings = append([]string{}, DefaultCompressionEncodings...)
	}
	if out.MinSize <= 0 {
		out.MinSize = DefaultCompressionMinSize
	}
	return out
}

// ParseCompressionEncodings parses the --compression flag value: a comma
// separated list of br, zstd, gzip, deflate, or one of the aliases:
//
//	"" / none / off  -> no compression
//	auto / all       -> br,zstd,gzip,deflate
func ParseCompressionEncodings(value string) ([]string, error) {
	value = strings.ToLower(strings.TrimSpace(value))

	switch value {
	case "", "none", "off":
		return nil, nil
	case "auto", "all":
		return append([]string{}, DefaultCompressionEncodings...), nil
	}

	encodingSet := map[string]bool{}
	for _, name := range DefaultCompressionEncodings {
		encodingSet[name] = true
	}

	var encodings []string
	seen := map[string]bool{}
	for _, raw := range strings.Split(value, ",") {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" || seen[name] {
			continue
		}
		if !encodingSet[name] {
			return nil, fmt.Errorf("unknown compression encoding %q, supported: br, zstd, gzip, deflate", name)
		}
		seen[name] = true
		encodings = append(encodings, name)
	}

	if len(encodings) == 0 {
		return nil, nil
	}
	return encodings, nil
}

// Compression negotiates Accept-Encoding and compresses eligible responses with
// br, zstd, gzip or deflate. Responses are streamed: Content-Length is removed
// and the body is encoded on the fly, so a large static asset is never buffered
// in memory.
//
// A response is compressed only when it is safe and useful:
//   - GET, status 200 (no 206/304/404), body not already encoded
//   - no Range request (a compressed 206 would break byte ranges)
//   - compressible Content-Type (text, js, json, xml, svg, wasm)
//   - known Content-Length >= MinSize
//   - not a WebSocket upgrade or an event stream
func Compression(cfg *CompressionConfig) zoox.Middleware {
	cfgX := normalizeCompressionConfig(cfg)
	pools := newEncoderPools(cfgX.Encodings, cfgX.Level)

	return func(ctx *zoox.Context) {
		req := ctx.Request
		if req.Method != http.MethodGet || req.Header.Get(headerUpgradeX) != "" ||
			strings.Contains(strings.ToLower(req.Header.Get(headerConnectionX)), "upgrade") ||
			strings.Contains(strings.ToLower(req.Header.Get(headerAcceptX)), "text/event-stream") {
			ctx.Next()
			return
		}

		encoding := negotiateEncoding(req.Header.Get(headerAcceptEncodingX), cfgX.Encodings)
		if encoding == "" {
			ctx.Next()
			return
		}

		original := ctx.Writer
		writer := &compressWriter{
			ResponseWriter: original,
			request:        req,
			encoding:       encoding,
			minSize:        cfgX.MinSize,
			pool:           pools[encoding],
			status:         http.StatusOK,
		}

		ctx.Writer = writer
		defer func() {
			writer.finish()
			ctx.Writer = original
		}()

		ctx.Next()
	}
}

// negotiateEncoding picks the client's most preferred encoding that the server
// supports. Ties keep the server preference order.
func negotiateEncoding(acceptEncoding string, order []string) string {
	accepted := parseAcceptEncoding(acceptEncoding)

	best := ""
	bestQ := 0.0
	for _, encoding := range order {
		q, ok := accepted[encoding]
		if !ok {
			if wildcard, wildcardOK := accepted["*"]; wildcardOK {
				q = wildcard
			} else {
				continue
			}
		}

		if q > bestQ {
			bestQ = q
			best = encoding
		}
	}

	return best
}

// parseAcceptEncoding parses "gzip, deflate, br;q=0.8, zstd" into name -> q,
// including the "*" wildcard entry when present.
func parseAcceptEncoding(value string) map[string]float64 {
	accepted := map[string]float64{}

	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		fields := strings.Split(part, ";")
		name := strings.ToLower(strings.TrimSpace(fields[0]))
		if name == "" {
			continue
		}

		q := 1.0
		for _, param := range fields[1:] {
			param = strings.TrimSpace(param)
			if strings.HasPrefix(param, "q=") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64); err == nil {
					q = parsed
				}
			}
		}

		accepted[name] = q
	}

	return accepted
}

// compressWriter defers the header decision until the response status, type and
// length are known, which is the first Write (or WriteHeaderNow/flush).
type compressWriter struct {
	zoox.ResponseWriter

	request  *http.Request
	encoding string
	minSize  int
	pool     *encoderPool

	status     int
	decided    bool
	headerSent bool
	encoder    compressEncoder
	plainSize  int64
}

func (w *compressWriter) WriteHeader(code int) {
	if code > 0 {
		w.status = code
	}
	// The actual status line is written by WriteHeaderNow, after decide() had a
	// chance to add Content-Encoding and drop Content-Length.
}

func (w *compressWriter) WriteHeaderNow() {
	w.decide()

	if !w.headerSent {
		w.headerSent = true
		w.ResponseWriter.WriteHeader(w.status)
	}
}

func (w *compressWriter) Write(data []byte) (int, error) {
	if !w.decided {
		w.WriteHeaderNow()
	}

	if w.encoder == nil {
		return w.ResponseWriter.Write(data)
	}

	if _, err := w.encoder.Write(data); err != nil {
		return 0, err
	}

	w.plainSize += int64(len(data))
	return len(data), nil
}

func (w *compressWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *compressWriter) Status() int {
	return w.status
}

// Size returns the number of uncompressed body bytes written by the handler.
func (w *compressWriter) Size() int {
	return int(w.plainSize)
}

func (w *compressWriter) Written() bool {
	return w.headerSent || w.plainSize > 0
}

func (w *compressWriter) Flush() {
	w.WriteHeaderNow()

	if w.encoder != nil {
		if flusher, ok := w.encoder.(interface{ Flush() error }); ok {
			_ = flusher.Flush()
		}
	}

	w.ResponseWriter.Flush()
}

// decide picks the representation once: compressed or passthrough.
func (w *compressWriter) decide() {
	if w.decided {
		return
	}
	w.decided = true

	if !w.shouldCompress() {
		return
	}

	header := w.Header()
	header.Set(headerContentEncodingX, w.encoding)
	appendVary(header, headerAcceptEncodingX)
	// The encoded length is not known before the body is sent; without
	// Content-Length Go uses chunked transfer encoding (HTTP/1.1) or lets the
	// HTTP/2 framing handle it.
	header.Del(headerContentLengthX)

	w.encoder = w.pool.acquire(w.ResponseWriter)
}

func (w *compressWriter) shouldCompress() bool {
	if w.status != http.StatusOK {
		return false
	}

	header := w.Header()
	if header.Get(headerContentEncodingX) != "" {
		return false
	}

	if strings.Contains(strings.ToLower(header.Get(headerCacheControlX)), "no-transform") {
		return false
	}

	if !isCompressibleContentType(header.Get(headerContentTypeX)) {
		return false
	}

	// A Range request produces a 206 with a byte slice that the client expects
	// to be unencoded; the status check above already rejects 206, this guard
	// covers handlers that ignore Range and still answer 200.
	if w.request.Header.Get(headerRangeX) != "" {
		return false
	}

	contentLength := header.Get(headerContentLengthX)
	if contentLength == "" {
		return false
	}

	size, err := strconv.ParseInt(contentLength, 10, 64)
	if err != nil || size < int64(w.minSize) {
		return false
	}

	return true
}

// finish flushes and closes the encoder after the handler chain returns.
func (w *compressWriter) finish() {
	w.WriteHeaderNow()

	if w.encoder != nil {
		_ = w.encoder.Close()
		w.pool.release(w.encoder)
		w.encoder = nil
	}
}

// appendVary appends value to the Vary header unless it is already listed.
func appendVary(header http.Header, value string) {
	for _, existing := range header.Values(headerVaryX) {
		for _, item := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(item), value) {
				return
			}
		}
	}

	header.Add(headerVaryX, value)
}

// compressibleTypes are matched as prefixes against the media type.
var compressibleTypes = []string{
	"text/",
	"application/javascript",
	"application/x-javascript",
	"application/ecmascript",
	"application/json",
	"application/ld+json",
	"application/manifest+json",
	"application/xml",
	"application/xhtml+xml",
	"application/rss+xml",
	"application/atom+xml",
	"application/wasm",
	"image/svg+xml",
	"application/x-ndjson",
}

func isCompressibleContentType(contentType string) bool {
	mediaType := strings.ToLower(strings.TrimSpace(contentType))
	if index := strings.IndexByte(mediaType, ';'); index >= 0 {
		mediaType = strings.TrimSpace(mediaType[:index])
	}
	if mediaType == "" {
		return false
	}

	for _, prefix := range compressibleTypes {
		if strings.HasPrefix(mediaType, prefix) {
			return true
		}
	}

	return false
}

// compressEncoder is the common interface of the four streaming encoders.
type compressEncoder interface {
	io.WriteCloser
	Reset(io.Writer)
}

// encoderPool recycles encoder instances. Compressing a large asset per request
// would otherwise allocate a new encoder (and its windows) every time.
type encoderPool struct {
	encoding string
	level    int
	pool     sync.Pool
}

func newEncoderPools(encodings []string, level int) map[string]*encoderPool {
	pools := map[string]*encoderPool{}
	for _, encoding := range encodings {
		pools[encoding] = &encoderPool{
			encoding: encoding,
			level:    level,
			pool: sync.Pool{
				New: func() interface{} {
					encoder, err := newCompressEncoder(encoding, io.Discard, level)
					if err != nil {
						panic(err)
					}
					return encoder
				},
			},
		}
	}
	return pools
}

func (p *encoderPool) acquire(writer io.Writer) compressEncoder {
	encoder := p.pool.Get().(compressEncoder)
	encoder.Reset(writer)
	return encoder
}

func (p *encoderPool) release(encoder compressEncoder) {
	encoder.Reset(io.Discard)
	p.pool.Put(encoder)
}

// levelOrDefault returns level, or the per-encoding default when level is 0.
func levelOrDefault(level, fallback int) int {
	if level > 0 {
		return level
	}
	return fallback
}

func newCompressEncoder(encoding string, writer io.Writer, level int) (compressEncoder, error) {
	switch encoding {
	case EncodingGzip:
		return gzip.NewWriterLevel(writer, levelOrDefault(level, gzip.DefaultCompression))
	case EncodingDeflate:
		return zlib.NewWriterLevel(writer, levelOrDefault(level, gzip.DefaultCompression))
	case EncodingBrotli:
		return brotli.NewWriterLevel(writer, levelOrDefault(level, 4)), nil
	case EncodingZstd:
		return zstd.NewWriter(
			writer,
			zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(levelOrDefault(level, 3))),
			zstd.WithEncoderConcurrency(1),
		)
	}

	return nil, fmt.Errorf("unsupported compression encoding %q", encoding)
}
