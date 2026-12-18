package mie

import (
	"net/http"
	"slices"
	"strings"
)

// negotiate 按 Accept 书写顺序返回第一个能产出的类型：ownMedia（string/[]byte 的天然类型）
// 或 offers 里已注册的格式。q 权重不参与，application/json;q=0 仍会选中 JSON。
func negotiate(accept, ownMedia string, offers []string) string {
	fallback := ownMedia
	if fallback == "" && len(offers) > 0 {
		fallback = offers[0]
	}

	if accept == "" || accept == MIMEAny {
		return fallback
	}

	// offers 只含已规范化的裸媒体名。
	// 无天然媒体且 Accept 精确命中时，跳过 nextAccept 与 covers 扫描。
	if ownMedia == "" && slices.Contains(offers, accept) {
		return accept
	}

	base, _, _ := strings.Cut(ownMedia, ";")
	for media, rest := "", accept; rest != ""; {
		media, rest = nextAccept(rest)
		if ownMedia != "" && covers(base, media) {
			return ownMedia
		}
		for _, o := range offers {
			if covers(o, media) {
				return o
			}
		}
	}

	return ""
}

// nextAccept 从 Accept 头取出下一段经 baseMedia 规范化的媒体类型及剩余串，忽略双引号参数值（含 \" 转义）内部的逗号。
func nextAccept(s string) (media, rest string) {
	for i, quoted := 0, false; i < len(s); i++ {
		switch {
		case s[i] == '"':
			quoted = !quoted
		case s[i] == '\\' && quoted:
			i++
		case s[i] == ',' && !quoted:
			return baseMedia(s[:i]), s[i+1:]
		}
	}
	return baseMedia(s), ""
}

// baseMedia 取媒体类型本身：去掉 ; 后的参数，忽略大小写与首尾空白。
func baseMedia(media string) string {
	base, _, _ := strings.Cut(media, ";")
	return strings.ToLower(strings.TrimSpace(base))
}

// covers 报告 Accept 项 media 是否可由 base 满足：完全相等、*/*、type/* 同族，
// 或同 top-level 的结构化后缀（application/vnd.api+json 可由 application/json 满足）。
func covers(base, media string) bool {
	if base == "" || media == "" {
		return false
	}

	if media == MIMEAny || media == base {
		return true
	}

	if strings.HasSuffix(media, "/*") && strings.HasPrefix(base, media[:len(media)-1]) {
		return true
	}

	major, suffix := suffixMedia(media)
	return major+suffix == base
}

// mediaOf 是值的天然媒体类型：string 是 text/plain，[]byte 靠嗅探；
// 其余类型没有天然类型，返回空串交给 offers（Codecs.Order）决定。
func mediaOf(v any) string {
	switch v := v.(type) {
	case string:
		return MIMEText
	case []byte:
		// 头在写 body 前已提交（write.go 的 commit），net/http 不会自动嗅探，必须自己来。
		return http.DetectContentType(v)
	default:
		return ""
	}
}

// suffixMedia 拆分结构化后缀（如 application/vnd.api+json -> "application/", "json"）；
// 无效或无后缀返回 ("", "")。分两段返回而非直接拼接，让调用方在本地栈上做 major+suffix 保持零分配。
func suffixMedia(media string) (majorSlash, suffix string) {
	slash := strings.IndexByte(media, '/')
	plus := strings.LastIndexByte(media, '+')
	if slash > 0 && plus > slash+1 && plus < len(media)-1 {
		return media[:slash+1], media[plus+1:]
	}
	return
}
