//go:build !race

package mie

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// makeRangeAllocReq 构造带 pad 个填充头的请求，使 r.Header.Clone() 产生可观测的额外分配。
func makeRangeAllocReq(target string, pad int, withRange bool) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for i := range pad {
		req.Header.Set("X-Pad-"+string(rune('A'+i)), "v")
	}
	if withRange {
		req.Header.Set(HeaderRange, "bytes=0-1")
	}
	return req
}

// Browse 目录列表不走 Range 逻辑，serveDir 携带 Range 头时不得触发无意义的 r.Header.Clone()。
// 依赖 testing.AllocsPerRun 穿过 sync.Pool，-race 下池会随机丢弃放回对象导致抖动，故仅在非 race 模式运行。
func TestServeDirBrowseRangeNoClone(t *testing.T) {
	r := New()
	r.Static("/open", fstest.MapFS{"dir/a.txt": {Data: []byte("a")}}, "", StaticConfig{Browse: true})

	reqNoRange := makeRangeAllocReq("/open/dir/", 8, false)
	reqWithRange := makeRangeAllocReq("/open/dir/", 8, true)

	// 预热池化对象与路由状态。
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRange)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /open/dir/ with Range: status=%d, want 200", rec.Code)
	}

	measure := func(req *http.Request) float64 {
		return testing.AllocsPerRun(20, func() {
			r.ServeHTTP(httptest.NewRecorder(), req)
		})
	}

	noRangeAllocs := measure(reqNoRange)
	withRangeAllocs := measure(reqWithRange)
	if withRangeAllocs > noRangeAllocs {
		t.Fatalf("Browse with Range allocated extra memory (possible r.Header.Clone): withRange=%.1f, noRange=%.1f",
			withRangeAllocs, noRangeAllocs)
	}
}

// 非 ReadSeeker 文件在请求不带 Range 头时，serveOpenFile 不得触发 r.Header.Clone()。
func TestServeOpenFileNoRangeNoClone(t *testing.T) {
	r := New()
	r.Static("/stream", nonSeekerFS{fstest.MapFS{"a.txt": {Data: []byte("hello")}}}, "")

	reqEmpty := makeRangeAllocReq("/stream/a.txt", 0, false)
	reqPadded := makeRangeAllocReq("/stream/a.txt", 16, false)

	// 预热池化对象与路由状态。
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, reqPadded)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /stream/a.txt: status=%d, want 200", rec.Code)
	}

	measure := func(req *http.Request) float64 {
		return testing.AllocsPerRun(20, func() {
			r.ServeHTTP(httptest.NewRecorder(), req)
		})
	}

	emptyAllocs := measure(reqEmpty)
	paddedAllocs := measure(reqPadded)
	if paddedAllocs > emptyAllocs {
		t.Fatalf("non-ReadSeeker file without Range allocated extra memory with headers (possible r.Header.Clone): padded=%.1f, empty=%.1f",
			paddedAllocs, emptyAllocs)
	}
}
