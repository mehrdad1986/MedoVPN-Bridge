package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const mediaChunkBytes int64 = 1 << 20

func shouldChunkMedia(r *http.Request, target string) bool {
	if r.Method != http.MethodGet || requestHasBody(r) || r.Header.Get("X-MedoFront-Chunk") != "" {
		return false
	}
	u, err := url.Parse(target)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return strings.HasPrefix(r.Header.Get("Range"), "bytes=") || strings.HasSuffix(host, ".googlevideo.com") || strings.HasSuffix(strings.ToLower(u.Path), ".mp4") || strings.HasSuffix(strings.ToLower(u.Path), ".webm")
}
func parseByteRange(raw string) (int64, int64, error) {
	parts := strings.Split(strings.TrimPrefix(raw, "bytes="), "-")
	if len(parts) != 2 || parts[0] == "" {
		return 0, 0, errors.New("unsupported byte range")
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 {
		return 0, 0, errors.New("invalid range start")
	}
	end := int64(-1)
	if parts[1] != "" {
		end, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil || end < start {
			return 0, 0, errors.New("invalid range end")
		}
	}
	return start, end, nil
}
func parseContentRange(raw string) (int64, int64, int64, error) {
	var start, end, total int64
	n, err := fmt.Sscanf(raw, "bytes %d-%d/%d", &start, &end, &total)
	if err != nil || n != 3 || start < 0 || end < start || total <= end {
		return 0, 0, 0, errors.New("invalid Content-Range")
	}
	return start, end, total, nil
}

// Apps Script's response format is buffered JSON. Request bounded origin
// ranges and stream their decoded bodies to the browser, releasing each
// chunk's memory before fetching the next. Never silently truncate a range.
func (p *proxyApp) relayMedia(in *http.Request, target string) (*http.Response, error) {
	u, _ := url.Parse(target)
	queryRange := u.Query().Get("range")
	raw := in.Header.Get("Range")
	fromQuery := false
	if raw == "" && queryRange != "" {
		raw = "bytes=" + queryRange
		fromQuery = true
	}
	start, end := int64(0), int64(-1)
	var err error
	if raw != "" {
		start, end, err = parseByteRange(raw)
		if err != nil {
			return p.relayBuffered(in, target)
		}
	}
	ctx, cancel := context.WithCancel(in.Context())
	requestChunk := func(offset, limit int64, etag string) (*http.Response, error) {
		r := in.Clone(ctx)
		r.Header = in.Header.Clone()
		r.Header.Set("X-MedoFront-Chunk", "1")
		r.Header.Set("Accept-Encoding", "identity")
		chunkTarget := target
		if fromQuery {
			v := *u
			q := v.Query()
			q.Set("range", fmt.Sprintf("%d-%d", offset, limit))
			v.RawQuery = q.Encode()
			chunkTarget = v.String()
			r.Header.Del("Range")
		} else {
			r.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, limit))
		}
		if etag != "" {
			r.Header.Set("If-Range", etag)
		}
		return p.relayBuffered(r, chunkTarget)
	}
	limit := mediaRangeEnd(start)
	if end >= 0 && end < limit {
		limit = end
	}
	first, err := requestChunk(start, limit, "")
	if err != nil {
		cancel()
		return nil, err
	}
	if encoding := first.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		if first.StatusCode == http.StatusPartialContent || (fromQuery && first.StatusCode == http.StatusOK) {
			cancel()
			first.Body.Close()
			return nil, errors.New("media server encoded a partial response despite requesting identity encoding")
		}
		cancel()
		return first, nil
	}
	var total, chunkEnd int64
	if fromQuery && end >= 0 && first.StatusCode == http.StatusOK {
		chunkEnd = start + first.ContentLength - 1
		total = end + 1
		if chunkEnd != limit {
			cancel()
			first.Body.Close()
			return nil, errors.New("media server did not return the requested query range")
		}
	} else if first.StatusCode == http.StatusPartialContent {
		var actualStart int64
		actualStart, chunkEnd, total, err = parseContentRange(first.Header.Get("Content-Range"))
		if err != nil || actualStart != start || chunkEnd > limit || first.ContentLength != chunkEnd-start+1 {
			cancel()
			first.Body.Close()
			return nil, errors.New("media server returned an inconsistent first range")
		}
	} else {
		cancel()
		return first, nil
	}
	if end < 0 || end >= total {
		end = total - 1
	}
	if chunkEnd >= end {
		if raw == "" {
			first.StatusCode, first.Status = http.StatusOK, "200 OK"
			first.Header.Del("Content-Range")
		}
		cancel()
		return first, nil
	}
	response := *first
	response.Header = first.Header.Clone()
	response.ContentLength = end - start + 1
	response.Header.Set("Content-Length", strconv.FormatInt(response.ContentLength, 10))
	if raw == "" || fromQuery {
		response.StatusCode = http.StatusOK
		response.Status = "200 OK"
		response.Header.Del("Content-Range")
	} else {
		response.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	}
	reader, writer := io.Pipe()
	response.Body = &cancelReadCloser{ReadCloser: reader, cancel: cancel}
	validatorHeader := "ETag"
	etag := first.Header.Get(validatorHeader)
	if etag == "" || strings.HasPrefix(etag, "W/") {
		validatorHeader = "Last-Modified"
		etag = first.Header.Get(validatorHeader)
	}
	go func() {
		defer cancel()
		current := first
		offset := start
		for {
			expected := chunkEnd - offset + 1
			n, copyErr := io.CopyN(writer, current.Body, expected)
			current.Body.Close()
			if copyErr != nil {
				writer.CloseWithError(copyErr)
				return
			}
			if n != expected {
				writer.CloseWithError(io.ErrUnexpectedEOF)
				return
			}
			offset = chunkEnd + 1
			if offset > end {
				writer.Close()
				return
			}
			nextEnd := mediaRangeEnd(offset)
			if nextEnd > end {
				nextEnd = end
			}
			current, err = requestChunk(offset, nextEnd, etag)
			if err != nil {
				writer.CloseWithError(err)
				return
			}
			if encoding := current.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
				current.Body.Close()
				writer.CloseWithError(errors.New("media server encoded a partial response despite requesting identity encoding"))
				return
			}
			if etag != "" && current.Header.Get(validatorHeader) != "" && current.Header.Get(validatorHeader) != etag {
				current.Body.Close()
				writer.CloseWithError(errors.New("media changed while downloading"))
				return
			}
			if fromQuery && current.StatusCode == http.StatusOK {
				chunkEnd = offset + current.ContentLength - 1
				if chunkEnd != nextEnd {
					current.Body.Close()
					writer.CloseWithError(errors.New("inconsistent media query range"))
					return
				}
			} else {
				a, b, t, parseErr := parseContentRange(current.Header.Get("Content-Range"))
				if current.StatusCode != 206 || parseErr != nil || a != offset || b > nextEnd || t != total || current.ContentLength != b-a+1 {
					current.Body.Close()
					writer.CloseWithError(errors.New("media server stopped honoring byte ranges"))
					return
				}
				chunkEnd = b
			}
		}
	}()
	return &response, nil
}

func mediaRangeEnd(start int64) int64 {
	if start > math.MaxInt64-mediaChunkBytes+1 {
		return math.MaxInt64
	}
	return start + mediaChunkBytes - 1
}

type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelReadCloser) Close() error { b.cancel(); return b.ReadCloser.Close() }

func (p *proxyApp) standaloneRoundTrip(in *http.Request, target string) (*http.Response, error) {
	if p.engine == nil || p.engine.isBlackout() {
		return nil, errors.New("standalone fronting cannot run during a blackout; use the Apps Script relay")
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" {
		return nil, errors.New("standalone fronting supports HTTPS destinations only")
	}
	ctx, cancel := context.WithCancel(in.Context())
	stopBase := func() bool { return false }
	if p.baseCtx != nil {
		stopBase = context.AfterFunc(p.baseCtx, cancel)
	}
	cleanup := func() { stopBase(); cancel() }
	r := in.Clone(ctx)
	r.URL = u
	r.RequestURI = ""
	r.Header = in.Header.Clone()
	stripHopByHop(r.Header)
	p.sentRequests.Add(1)
	p.frontedRequests.Add(1)
	if in.ContentLength > 0 {
		p.sentBytes.Add(uint64(in.ContentLength))
	}
	started := time.Now()
	response, err := p.http.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		cleanup()
		if !errors.Is(err, context.Canceled) {
			p.recordFailure(err.Error())
		}
		return nil, err
	}
	p.receivedResponses.Add(1)
	// The browser-facing connection has its own lifetime and framing. Never
	// pass through origin connection controls or HTTP/3 alternative routes.
	response.Header = response.Header.Clone()
	stripHopByHop(response.Header)
	response.Header.Del("Alt-Svc")
	response.Body = &frontingCountBody{ReadCloser: response.Body, app: p, ctx: ctx, started: started, firstByte: time.Since(started), remaining: response.ContentLength, cleanup: cleanup}
	return response, nil
}

type frontingCountBody struct {
	io.ReadCloser
	app       *proxyApp
	ctx       context.Context
	started   time.Time
	firstByte time.Duration
	remaining int64
	completed sync.Once
	cleanup   func()
}

func (b *frontingCountBody) Read(data []byte) (int, error) {
	n, err := b.ReadCloser.Read(data)
	if err != nil && b.ctx != nil && b.ctx.Err() != nil {
		err = b.ctx.Err()
	}
	b.app.receivedBytes.Add(uint64(n))
	if b.remaining >= 0 {
		b.remaining -= int64(n)
	}
	if err == io.EOF || (err == nil && b.remaining == 0) {
		b.finish(nil)
	} else if err != nil {
		b.finish(err)
	}
	return n, err
}

func (b *frontingCountBody) finish(err error) {
	b.completed.Do(func() {
		if err != nil && b.ctx != nil && b.ctx.Err() != nil {
			err = b.ctx.Err()
		}
		if err == nil {
			b.app.recordSuccess(b.firstByte, time.Since(b.started))
		} else if !errors.Is(err, context.Canceled) {
			b.app.recordFailure(err.Error())
		}
	})
}

func (b *frontingCountBody) Close() error {
	err := b.ReadCloser.Close()
	if b.remaining == 0 {
		b.finish(err)
	}
	b.cleanup()
	return err
}
