package limiter

import (
	"hash/maphash"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/baagod/mie"
)

// newSingleShardLimiter 构造总桶数为 256*buckets 的测试限流器，低 8 位为 0（<<8）的 h 全部落入 0 号分片。
func newSingleShardLimiter(buckets int, interval, burst int64) *limiter {
	return &limiter{
		buckets:  make([][8]slot, 256*buckets),
		interval: interval,
		limit:    burst * interval,
		burst:    burst,
	}
}

// allowSingle 构造单桶限流器并预置 reset，用于直接验证 (*limiter).allow 的纯 GCRA 数学不变量。
func allowSingle(now, reset, interval, burst, cost int64) (used, retry int64, allowed bool) {
	const h = uint64(1) << 8 // 低 8 位为 0，稳定落入 0 号分片 0 号桶
	l := newSingleShardLimiter(1, interval, burst)
	if reset != 0 {
		l.buckets[0][0] = slot{h: h, reset: reset}
	}
	used, retry = l.allow(h, now, cost)
	return used, retry, retry == 0
}

func TestGCRAAllow(t *testing.T) {
	t.Parallel()
	const (
		interval int64 = 100
		burst    int64 = 5
	)

	tests := []struct {
		name      string
		now       int64
		reset     int64
		cost      int64
		wantUsed  int64
		wantRetry int64
		wantOK    bool
	}{
		{
			name:     "first_request_zero_now",
			now:      0,
			reset:    0,
			cost:     1,
			wantUsed: 100,
			wantOK:   true,
		},
		{
			name:     "first_request_nonzero_now",
			now:      1000,
			reset:    0,
			cost:     1,
			wantUsed: 100,
			wantOK:   true,
		},
		{
			name:     "exact_burst_boundary_allowed",
			now:      1000,
			reset:    1400, // 剩余占用 400 + cost(1)*100 == 500 == limit
			cost:     1,
			wantUsed: 500,
			wantOK:   true,
		},
		{
			name:      "over_limit_by_1ns_rejected",
			now:       1000,
			reset:     1401, // 剩余占用 401 + 100 == 501 > 500
			cost:      1,
			wantUsed:  401,
			wantRetry: 1,
			wantOK:    false,
		},
		{
			name:     "idle_past_reset_restarts_from_now",
			now:      5000,
			reset:    1400,
			cost:     2,
			wantUsed: 200,
			wantOK:   true,
		},
		{
			name:     "full_burst_single_cost_allowed",
			now:      1000,
			reset:    1000,
			cost:     5,
			wantUsed: 500,
			wantOK:   true,
		},
		{
			name:      "weighted_cost_rejected_with_exact_retry",
			now:       1000,
			reset:     1300, // 剩余 300 + cost(3)*100 == 600 > 500 -> retry 100
			cost:      3,
			wantUsed:  300,
			wantRetry: 100,
			wantOK:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			used, retry, ok := allowSingle(tc.now, tc.reset, interval, burst, tc.cost)
			if ok != tc.wantOK || used != tc.wantUsed || retry != tc.wantRetry {
				t.Fatalf("allowSingle(%d, %d, cost=%d) = (used=%d, retry=%d, ok=%v), want (used=%d, retry=%d, ok=%v)",
					tc.now, tc.reset, tc.cost, used, retry, ok, tc.wantUsed, tc.wantRetry, tc.wantOK)
			}
		})
	}
}

func TestGCRAAllowSequence(t *testing.T) {
	t.Parallel()
	const (
		interval int64 = 100
		burst    int64 = 3
		h              = uint64(1) << 8
	)

	l := newSingleShardLimiter(1, interval, burst)
	steps := []struct {
		now       int64
		cost      int64
		wantOK    bool
		wantUsed  int64
		wantRetry int64
	}{
		// t=1000 连续打满 3 次突发
		{now: 1000, cost: 1, wantOK: true, wantUsed: 100},
		{now: 1000, cost: 1, wantOK: true, wantUsed: 200},
		{now: 1000, cost: 1, wantOK: true, wantUsed: 300},
		// 第 4 次被拒，需要等 100
		{now: 1000, cost: 1, wantOK: false, wantUsed: 300, wantRetry: 100},
		// 差 1ns 仍被拒，retry 精确缩到 1
		{now: 1099, cost: 1, wantOK: false, wantUsed: 201, wantRetry: 1},
		// 刚好等到 t=1100，放行并推进 reset 到 1400（used=300）
		{now: 1100, cost: 1, wantOK: true, wantUsed: 300},
		// 长时间空闲后（t=2000 > reset=1400），一口气消耗满 burst=3
		{now: 2000, cost: 3, wantOK: true, wantUsed: 300},
	}

	for i, step := range steps {
		used, retry := l.allow(h, step.now, step.cost)
		ok := retry == 0
		if ok != step.wantOK || used != step.wantUsed || retry != step.wantRetry {
			t.Fatalf("step %d (now=%d, cost=%d): got (used=%d, retry=%d, ok=%v), want (used=%d, retry=%d, ok=%v)",
				i, step.now, step.cost, used, retry, ok, step.wantUsed, step.wantRetry, step.wantOK)
		}
	}
}

func TestSlotAndShardLayout(t *testing.T) {
	t.Parallel()
	if got := unsafe.Sizeof(slot{}); got != 16 {
		t.Fatalf("unsafe.Sizeof(slot{}) = %d, want 16", got)
	}
	if got := unsafe.Sizeof([8]slot{}); got != 128 {
		t.Fatalf("unsafe.Sizeof([8]slot{}) = %d, want 128 (2 cache lines)", got)
	}
	if got := unsafe.Sizeof(shard{}); got != 64 {
		t.Fatalf("unsafe.Sizeof(shard{}) = %d, want 64 (1 cache line)", got)
	}
}

func TestShardAllow(t *testing.T) {
	t.Parallel()
	const (
		interval int64 = 100
		burst    int64 = 2
	)

	l := newSingleShardLimiter(1, interval, burst)
	h0 := uint64(1001) << 8

	// 1. 同一指纹连续打满 burst=2，第 3 次被拒且槽位不被篡改
	if used, retry := l.allow(h0, 1000, 1); retry != 0 || used != 100 {
		t.Fatalf("1st allow = (%d, %d), want (100, 0)", used, retry)
	}
	if used, retry := l.allow(h0, 1000, 1); retry != 0 || used != 200 {
		t.Fatalf("2nd allow = (%d, %d), want (200, 0)", used, retry)
	}
	if used, retry := l.allow(h0, 1000, 1); used != 200 || retry != 100 {
		t.Fatalf("3rd allow = (%d, %d), want (200, 100)", used, retry)
	}

	// 2. 填满其余 7 个槽，刻意让 3 号槽 reset=1100 最小（小于 0 号槽的 1200），并校验 8 个槽全部落位
	nows := [8]int64{0, 1300, 1400, 1000, 1500, 1600, 1700, 1800}
	for i := 1; i < 8; i++ {
		h := uint64(2000+i) << 8
		if _, retry := l.allow(h, nows[i], 1); retry != 0 {
			t.Fatalf("fill slot %d failed", i)
		}
	}
	if got := l.buckets[0][0]; got != (slot{h: h0, reset: 1200}) {
		t.Fatalf("slot[0] = %+v, want {h:%d reset:1200}", got, h0)
	}
	for i := 1; i < 8; i++ {
		want := slot{h: uint64(2000+i) << 8, reset: nows[i] + interval}
		if got := l.buckets[0][i]; got != want {
			t.Fatalf("slot[%d] = %+v, want %+v", i, got, want)
		}
	}

	// 3. 第 9 个不同指纹进来，应精准淘汰 reset 最小的 3 号槽（reset=1100），且不误伤 0 号槽
	h9 := uint64(3000) << 8
	if used, retry := l.allow(h9, 2000, 1); retry != 0 || used != 100 {
		t.Fatalf("9th key allow = (%d, %d), want (100, 0)", used, retry)
	}
	if got := l.buckets[0][3]; got != (slot{h: h9, reset: 2100}) {
		t.Fatalf("evicted slot[3] = %+v, want {h:%d reset:2100}", got, h9)
	}
	if got := l.buckets[0][0]; got != (slot{h: h0, reset: 1200}) {
		t.Fatalf("slot[0] unexpectedly evicted: %+v", got)
	}

	// 4. 命中非 0 号槽（5 号槽原 reset=1700），校验剩余占用与原地更新
	h5 := uint64(2005) << 8
	if used, retry := l.allow(h5, 1650, 1); retry != 0 || used != 150 {
		t.Fatalf("hit slot[5] allow = (%d, %d), want (150, 0)", used, retry)
	}
	if got := l.buckets[0][5]; got != (slot{h: h5, reset: 1800}) {
		t.Fatalf("slot[5] after hit = %+v, want {h:%d reset:1800}", got, h5)
	}

	// 5. 此时 0 号槽（reset=1200）为全场最小，新指纹进来应精准淘汰 0 号槽
	h10 := uint64(4000) << 8
	if used, retry := l.allow(h10, 2200, 1); retry != 0 || used != 100 {
		t.Fatalf("10th key allow = (%d, %d), want (100, 0)", used, retry)
	}
	if got := l.buckets[0][0]; got != (slot{h: h10, reset: 2300}) {
		t.Fatalf("evicted slot[0] = %+v, want {h:%d reset:2300}", got, h10)
	}
}

func TestShardAllowConcurrent(t *testing.T) {
	t.Parallel()
	l := newSingleShardLimiter(4, 100, 10)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				h := uint64(g*1000+i%16) << 8
				l.allow(h, int64(i*50), 1)
			}
		})
	}
	wg.Wait()
}

func TestCeilSec(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ns   int64
		want int64
	}{
		{"min_int64", math.MinInt64, 0},
		{"negative_one", -1, 0},
		{"zero", 0, 0},
		{"one_ns", 1, 1},
		{"sub_second", int64(time.Second) - 1, 1},
		{"exact_second", int64(time.Second), 1},
		{"just_over_second", int64(time.Second) + 1, 2},
		{"three_seconds", int64(3 * time.Second), 3},
		{"max_int64", math.MaxInt64, math.MaxInt64/int64(time.Second) + 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ceilSec(tc.ns); got != tc.want {
				t.Fatalf("ceilSec(%d) = %d, want %d", tc.ns, got, tc.want)
			}
		})
	}
}

func FuzzGCRAAllow(f *testing.F) {
	f.Add(int64(1000), int64(0), int64(100), int64(5), int64(1))
	f.Add(int64(1000), int64(1500), int64(100), int64(5), int64(3))

	f.Fuzz(func(t *testing.T, now, reset, interval, burst, cost int64) {
		if now < 0 || reset < 0 || interval <= 0 || burst <= 0 || cost <= 0 || cost > burst {
			return
		}
		// 对齐启动期契约：limit = burst*interval <= maxSpan（365 天），且单调时钟远未触顶。
		if burst > maxSpan/interval {
			return
		}
		limit := burst * interval
		if now > math.MaxInt64-2*maxSpan || reset > now+limit {
			return
		}

		used, retry, ok := allowSingle(now, reset, interval, burst, cost)

		switch {
		case ok:
			if retry != 0 {
				t.Fatalf("allowed must have retry==0, got %d", retry)
			}
			if used < cost*interval || used > limit {
				t.Fatalf("used=%d out of [%d, %d]", used, cost*interval, limit)
			}
		default:
			if wantUsed := max(reset-now, 0); used != wantUsed || retry <= 0 {
				t.Fatalf("rate-limited violated: used=%d (want %d), retry=%d (want >0)", used, wantUsed, retry)
			}
			// 精确性不变量：等待刚好 retry 后必放行，少等 1ns 必仍被拒。
			if _, _, okAtRetry := allowSingle(now+retry, reset, interval, burst, cost); !okAtRetry {
				t.Fatalf("expected allowed at now+retry (%d+%d)", now, retry)
			}
			if retry > 1 {
				if _, _, okBefore := allowSingle(now+retry-1, reset, interval, burst, cost); okBefore {
					t.Fatalf("expected rejected at now+retry-1 (%d+%d-1)", now, retry)
				}
			}
		}
	})
}

func BenchmarkShardAllow(b *testing.B) {
	b.Run("HitSlot0", func(b *testing.B) {
		l := newSingleShardLimiter(1, 100, 5)
		h := uint64(1001) << 8
		var now int64 = 1000
		b.ReportAllocs()
		for b.Loop() {
			l.allow(h, now, 1)
			now += 100
		}
	})

	b.Run("EvictFullBucket", func(b *testing.B) {
		l := newSingleShardLimiter(1, 100, 5)
		for i := range 8 {
			l.allow(uint64(i+1)<<8, int64(1000+i*10), 1)
		}
		var seq uint64 = 100
		var now int64 = 2000
		b.ReportAllocs()
		for b.Loop() {
			seq++
			now += 10
			l.allow(seq<<8, now, 1)
		}
	})

	b.Run("Parallel256Shards", func(b *testing.B) {
		l := newSingleShardLimiter(32, 100, 5)
		b.ReportAllocs()
		var gid atomic.Uint64
		b.RunParallel(func(pb *testing.PB) {
			h := gid.Add(1) * 0x517cc1b727220a95
			var now int64 = 1000
			for pb.Next() {
				h += 0x9e3779b97f4a7c15
				now += 100
				l.allow(h, now, 1)
			}
		})
	})
}

func TestWriteHeadersClampsNegativeRemaining(t *testing.T) {
	t.Parallel()
	const sec = int64(time.Second)
	const h = uint64(1) << 8

	l := newSingleShardLimiter(1, sec, 2)
	l.policy = `"default";q=2;w=1`
	// 模拟锁外时钟乱序：并发协程先写入 reset=4s，当前协程以较早 now=1s 入锁导致 used=3s > limit(2s)
	l.buckets[0][0] = slot{h: h, reset: 4 * sec}

	used, retry := l.allow(h, sec, 1)
	if used != 3*sec || retry != 2*sec {
		t.Fatalf("allow out-of-order = (%d, %d), want (%d, %d)", used, retry, 3*sec, 2*sec)
	}

	app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	app.Get("/h", func(c *mie.Ctx, _ struct{}) error {
		l.writeHeaders(c, used, ceilSec(retry))
		return nil
	})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/h", nil))
	if got := rec.Header().Get("RateLimit"); got != `"default";r=0;t=3` {
		t.Fatalf("RateLimit = %q, want %q", got, `"default";r=0;t=3`)
	}
	if got := rec.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want 2", got)
	}
}

func TestEntriesBucketAlignment(t *testing.T) {
	// 不加 t.Parallel()：通过 TotalAlloc 差值间接校验 New 内联的桶容量对齐，避免并行测试干扰统计。
	const bucketBytes = uint64(unsafe.Sizeof([8]slot{}))
	base := uint64(unsafe.Sizeof(limiter{}))
	runtime.KeepAlive(New(Config{Entries: 1}))

	cases := []struct {
		entries     int
		wantBuckets uint64
	}{
		{0, 8192},
		{1, 256},
		{2048, 256},
		{2049, 512},
		{65536, 8192},
		{65537, 16384},
	}
	for _, tc := range cases {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		fn := New(Config{Entries: tc.entries})
		runtime.ReadMemStats(&after)
		runtime.KeepAlive(fn)

		got := after.TotalAlloc - before.TotalAlloc
		want := tc.wantBuckets * bucketBytes
		if got < want+base || got >= want*2+base {
			t.Fatalf("Entries=%d allocated %d B, want in [%d, %d) (buckets=%d)",
				tc.entries, got, want+base, want*2+base, tc.wantBuckets)
		}
	}
}

func TestHandleRereadsClockOnRejectPath(t *testing.T) {
	const interval = int64(25 * time.Millisecond)
	l := newSingleShardLimiter(1, interval, 2)
	l.seed = maphash.MakeSeed()
	l.epoch = time.Now()
	entered := make(chan struct{})
	l.key = func(*mie.Ctx) (string, int) {
		close(entered)
		return "tenant-a", 1
	}

	h := maphash.String(l.seed, "tenant-a")
	s := &l.shards[uint8(h)]

	a := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	a.Use(l.handle)
	a.Handle("GET", "/ping", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })

	// 先占住分片锁，让协程 A 穿过 Key 并在锁外带走过期 now≈0 后阻塞在抢锁处
	s.mu.Lock()
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		a.ServeHTTP(rec, req)
	}()
	<-entered

	// 等待超过 limit(50ms) 后直接写入同键已消费 1 次的槽位（仍余 1 次配额）
	time.Sleep(60 * time.Millisecond)
	now := max(int64(time.Since(l.epoch)), 0)
	l.buckets[h&uint64(len(l.buckets)-1)][0] = slot{h: h, reset: now + interval}
	s.mu.Unlock()

	<-done
	if rec.Code != http.StatusOK {
		t.Fatalf("stale clock caused false rejection: status = %d, want 200", rec.Code)
	}
}

func TestMultiBucketAddressing(t *testing.T) {
	t.Parallel()
	l := newSingleShardLimiter(2, 100, 1) // 512 桶，低 8 位为 0 时按第 8 位分流至 buckets[0] 与 buckets[256]

	const h1 = uint64(1) << 8 // 应落入 buckets[256]
	if _, retry := l.allow(h1, 1000, 1); retry != 0 {
		t.Fatalf("h1 first allow retry = %d, want 0", retry)
	}

	// 写入 9 个低 9 位全为 0 的键，填满并驱逐 buckets[0]（不得波及 buckets[256]）
	for i := range 9 {
		h0 := uint64(i+1) << 9
		if _, retry := l.allow(h0, 1000+int64(i), 1); retry != 0 {
			t.Fatalf("h0[%d] allow retry = %d, want 0", i, retry)
		}
	}

	if got := l.buckets[256][0].h; got != h1 {
		t.Fatalf("buckets[256][0].h = %#x, want %#x", got, h1)
	}
	if _, retry := l.allow(h1, 1000, 1); retry == 0 {
		t.Fatal("h1 was evicted by buckets[0] traffic; multi-bucket mask broken")
	}
}

func TestHandleRereadClampsExpiredSlot(t *testing.T) {
	const interval = int64(25 * time.Millisecond)
	l := newSingleShardLimiter(1, interval, 2)
	l.seed = maphash.MakeSeed()
	l.epoch = time.Now()
	l.policy = `"default";q=2;w=1`

	entered := make(chan struct{})
	var once sync.Once
	l.key = func(*mie.Ctx) (string, int) {
		once.Do(func() { close(entered) })
		return "tenant-a", 1
	}

	h := maphash.String(l.seed, "tenant-a")
	idx := h & uint64(len(l.buckets)-1)
	s := &l.shards[uint8(h)]
	// 预置接近过期的 reset=40ms：t≈0 读表得 used=40ms、next=65ms > limit(50ms)，必进锁内复读分支
	l.buckets[idx][0] = slot{h: h, reset: int64(40 * time.Millisecond)}

	a := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	a.Use(l.handle)
	a.Handle("GET", "/ping", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })

	s.mu.Lock()
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ping", nil))
	}()
	<-entered

	// 等待至 t≥80ms > reset(40ms)，使复读时 reset-now 为负，验证零下限钳位
	time.Sleep(80 * time.Millisecond)
	beforeUnlock := max(int64(time.Since(l.epoch)), 0)
	s.mu.Unlock()
	<-done

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("RateLimit"); got != `"default";r=1;t=1` {
		t.Fatalf("RateLimit = %q, want %q", got, `"default";r=1;t=1`)
	}
	if got := l.buckets[idx][0].reset; got < beforeUnlock+interval {
		t.Fatalf("slot.reset = %d, want >= %d", got, beforeUnlock+interval)
	}

	// 剩余 1 次配额打满后应精准触发 429
	rec2 := httptest.NewRecorder()
	a.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/ping", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("2nd status = %d, want 200", rec2.Code)
	}
	rec3 := httptest.NewRecorder()
	a.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/ping", nil))
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd status = %d, want 429", rec3.Code)
	}
}
