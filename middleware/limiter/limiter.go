package limiter

import (
	"cmp"
	"hash/maphash"
	"math/bits"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/baagod/mie"
	"github.com/baagod/mie/internal/xslices"
)

const (
	maxSpan    = int64(365 * 24 * time.Hour) // 365 天最大记账跨度（远小于 int64 纳秒 292 年上限，防热路径溢出）
	maxEntries = 1 << 26                     // 67,108,864 槽（1 GB 单机硬上限，防启动期 OOM）
)

// ErrLimited 是请求触发速率限制且未配置自定义 Reject 回调时返回的默认 429 错误。
var ErrLimited = mie.Status429TooManyRequests("too many requests")

// slot 为 16B 纯值槽位（无指针免 GC 扫描），每 8 槽构成 128B（2 条缓存行）组相联桶。
type slot struct {
	h     uint64
	reset int64 // 0 表示空槽
}

// shard 填充至 64B 独占缓存行以防多核伪共享，且全无指针免 GC 扫描。
type shard struct {
	mu sync.Mutex
	_  [56]byte
}

type limiter struct {
	shards   [256]shard // 置首与后续只读字段自然隔离缓存行
	buckets  [][8]slot  // 长度为 256*2^k，故 h&(len-1) 同桶必同分片 uint8(h)
	seed     maphash.Seed
	ipSeed   maphash.Seed
	epoch    time.Time
	interval int64
	limit    int64
	burst    int64
	policy   string // 非空即开启 Headers
	key      func(*mie.Ctx) (string, int)
	reject   func(*mie.Ctx, Reject) error
}

// Reject 向 Reject 回调传递被拒请求的上下文信息。
type Reject struct {
	Key        string        // 自定义 Key 回调返回的键；走默认 IP 限流时为空字符串
	Cost       int           // 本次请求扣减权重
	RetryAfter time.Duration // 建议等待时长（向上取整至整秒，与 Retry-After 头一致；非法权重被拒时为 0）
}

// Config 配置单机速率限制中间件，所有字段均可选。
type Config struct {
	// Limit 每个 Window 内允许的基准请求配额；为 0 时默认 100，负数 panic。
	Limit int
	// Window 基准统计时间窗；为 0 时默认 1 分钟，负数或 Window/Limit < 1ns 时 panic。
	Window time.Duration
	// Burst 最大突发配额（可小于或大于 Limit）；为 0 时默认等于 Limit，负数或突发跨度超 365 天时 panic。
	Burst int
	// Key 可选的限流键与权重回调：
	// ("", 0) 跳过限流，("", >0) 沿用默认 IP 指纹（IPv6 按 /64 聚合）按 cost 扣费，(非空, 0) 按权重 1 扣费，
	// 非法 cost 直接拒绝；留空时按 c.IP() 计费（非法 IP 保守放行）。
	Key func(*mie.Ctx) (key string, cost int)
	// Reject 可选的拒绝回调，触发前已按需写入 Retry-After（及开启 Headers 时的配额头）；留空时返回 ErrLimited。
	Reject func(*mie.Ctx, Reject) error
	// Headers 是否输出 IETF RateLimit 与 RateLimit-Policy 响应头（剩余配额 r 按 Burst 计算，
	// w 向上取整至整秒，非整秒或亚秒级 Window 下按整秒通告）；
	// 默认关闭以保持静默热路径零分配（被拒且需等待时仍输出 Retry-After）。
	Headers bool
	// Entries 固定总槽位目标容量，启动期向上对齐至 256×8×2^k；为 0 时默认 65536（约 1 MiB），超出 [0, 67108864] 时 panic。
	Entries int
}

// New 返回单机零依赖 GCRA 速率限制中间件；最多接受 1 个 Config，配置非法时启动期直接 panic。
func New(cfg ...Config) mie.HandlerFunc[struct{}, error] {
	if len(cfg) > 1 {
		panic("limiter: at most one Config allowed")
	}

	c := xslices.First(cfg)
	if c.Limit < 0 || c.Window < 0 || c.Burst < 0 {
		panic("limiter: Limit, Window, and Burst must be non-negative")
	}

	if c.Entries < 0 || c.Entries > maxEntries {
		panic("limiter: Entries must be between 0 and 67108864")
	}

	c.Limit = cmp.Or(c.Limit, 100)
	c.Window = cmp.Or(c.Window, time.Minute)
	c.Entries = cmp.Or(c.Entries, 65536)
	burst, interval := int64(cmp.Or(c.Burst, c.Limit)), int64(c.Window)/int64(c.Limit)

	if interval == 0 {
		panic("limiter: emission interval must be at least 1ns")
	}

	if burst > maxSpan/interval {
		panic("limiter: burst window exceeds 365 days")
	}

	l := &limiter{
		// 按 256 分片×8 槽(2048)向上对齐至 2 的幂；减 1 避免 2048/65536 等边界翻倍。
		buckets:  make([][8]slot, 256<<bits.Len(uint((c.Entries-1)/2048))),
		seed:     maphash.MakeSeed(),
		ipSeed:   maphash.MakeSeed(),
		epoch:    time.Now(),
		interval: interval,
		limit:    burst * interval,
		burst:    burst,
		key:      c.Key,
		reject:   c.Reject,
	}

	if c.Headers {
		l.policy = `"default";q=` + strconv.Itoa(c.Limit) +
			";w=" + strconv.FormatInt(ceilSec(int64(c.Window)), 10)
	}

	return l.handle
}

func (l *limiter) handle(c *mie.Ctx, _ struct{}) error {
	if err := c.Err(); err != nil {
		return err
	}

	cost, key := 1, ""
	if l.key != nil {
		if key, cost = l.key(c); key == "" && cost == 0 {
			return c.Next()
		}
		if cost = cmp.Or(cost, 1); cost < 0 || int64(cost) > l.burst {
			if l.reject != nil {
				return l.reject(c, Reject{Key: key, Cost: cost})
			}
			return ErrLimited
		}
	}

	var h uint64
	if key != "" {
		h = maphash.String(l.seed, key)
	} else if ip, err := netip.ParseAddr(c.IP()); err != nil {
		return c.Next()
	} else if ip = ip.Unmap(); ip.Is4() {
		b := ip.As4()
		h = maphash.Bytes(l.ipSeed, b[:])
	} else {
		b := ip.As16()
		h = maphash.Bytes(l.ipSeed, b[:8])
	}

	used, retry := l.allow(h, max(int64(time.Since(l.epoch)), 0), int64(cost))
	sec := ceilSec(retry)

	if l.policy != "" {
		l.writeHeaders(c, used, sec)
	} else if sec > 0 {
		c.W.Header()[mie.HeaderRetryAfter] = []string{strconv.FormatInt(sec, 10)}
	}

	if sec == 0 {
		return c.Next()
	}

	if l.reject != nil {
		return l.reject(c, Reject{Key: key, Cost: cost, RetryAfter: time.Duration(sec) * time.Second})
	}

	return ErrLimited
}

func (l *limiter) allow(h uint64, now, cost int64) (used, retry int64) {
	s := &l.shards[uint8(h)]
	s.mu.Lock()
	b, pos := &l.buckets[h&uint64(len(l.buckets)-1)], 0

	var reset int64
	for i, r := 0, b[0].reset; i < len(b); i++ {
		if p := b[i]; p.h == h {
			pos, reset, used = i, p.reset, max(p.reset-now, 0)
			break
		} else if p.reset < r {
			pos, r = i, p.reset
		}
	}

	// handle 已保证 1 <= cost <= burst；pos&7 消除写回边界检查，retry == 0 即放行。
	delta := cost * l.interval
	next := used + delta
	if next > l.limit && !l.epoch.IsZero() {
		// 仅在拟拒绝时于锁内复读时钟，避免放行快路径拉长临界区，同时消除过期 now 导致的误限流。
		now = max(int64(time.Since(l.epoch)), 0)
		used = max(reset-now, 0)
		next = used + delta
	}

	if next <= l.limit {
		used, b[pos&7] = next, slot{h, now + next}
	} else {
		retry = next - l.limit
	}

	s.mu.Unlock()
	return
}

func (l *limiter) writeHeaders(c *mie.Ctx, used, sec int64) {
	buf, wh := [64]byte{}, c.W.Header()
	b := strconv.AppendInt(append(buf[:0], `"default";r=`...), max(l.limit-used, 0)/l.interval, 10)
	b = strconv.AppendInt(append(b, ";t="...), ceilSec(used), 10)
	if sec == 0 {
		vals := [2]string{l.policy, string(b)}
		wh[mie.HeaderRateLimitPolicy] = slices.Clip(vals[:1])
		wh[mie.HeaderRateLimit] = vals[1:]
		return
	}
	vals := [3]string{l.policy, string(b), strconv.FormatInt(sec, 10)}
	wh[mie.HeaderRateLimitPolicy] = slices.Clip(vals[:1])
	wh[mie.HeaderRateLimit] = slices.Clip(vals[1:2])
	wh[mie.HeaderRetryAfter] = vals[2:]
}

func ceilSec(ns int64) int64 {
	if ns <= 0 {
		return 0
	}
	return (ns-1)/int64(time.Second) + 1
}
