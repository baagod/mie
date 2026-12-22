package mie

import (
	"net/http"
	"slices"
	"strings"
)

// negotiate 按 Accept 书写顺序返回第一个能产出的类型：ownMedia（string/[]byte 的天然类型）
// 或 offers 里已注册的格式。q 权重不参与，application/json;q=0 仍会选中 JSON。
func negotiate(accepts []string, ownMedia string, offers []string) string {
	if len(accepts) == 1 {
		switch a := accepts[0]; {
		case a == "", a == MIMEAny:
			accepts = nil
		case ownMedia == "" && slices.Contains(offers, a):
			return a
		}
	}

	first := ownMedia
	if first == "" && len(offers) > 0 {
		first = offers[0]
	}

	if len(accepts) == 0 || first == "" {
		return first
	}

	base := ownMedia
	if i := strings.IndexByte(base, ';'); i >= 0 {
		base = base[:i]
	}

	for _, hdr := range accepts {
		for media, rest := "", hdr; rest != ""; {
			switch media, rest = nextAccept(rest); media {
			case "":
				continue
			case MIMEAny:
				return first
			}
			if base != "" && covers(base, media) {
				return ownMedia
			}
			for _, o := range offers {
				if covers(o, media) {
					return o
				}
			}
		}
	}

	return ""
}

// nextAccept 从 Accept 头取出下一段经 baseMedia 规范化的媒体类型及剩余串，忽略双引号参数值（含 \" 转义）内部的逗号。
func nextAccept(s string) (media, rest string) {
	i := strings.IndexByte(s, ',')
	if i >= 0 && strings.IndexByte(s[:i], '"') >= 0 {
		var quoted bool
		for i = 0; i < len(s) && (quoted || s[i] != ','); i++ {
			if s[i] == '"' {
				quoted = !quoted
			} else if s[i] == '\\' && quoted {
				i++
			}
		}
	}
	if i < 0 || i >= len(s) {
		return baseMedia(s), ""
	}
	return baseMedia(s[:i]), s[i+1:]
}

// baseMedia 取媒体类型本身：去掉 ; 后的参数，忽略大小写与首尾空白。
func baseMedia(media string) string {
	if i := strings.IndexByte(media, ';'); i >= 0 {
		media = media[:i]
	}
	return strings.ToLower(strings.TrimSpace(media))
}

// covers 报告 Accept 项 media 是否可由 base 满足：完全相等、type/* 同族，
// 或同 top-level 的结构化后缀（application/vnd.api+json 可由 application/json 满足）。
// 调用方保证 base 与 media 非空且 media != MIMEAny。
func covers(base, media string) bool {
	if media == base {
		return true
	}
	if strings.HasSuffix(media, "/*") {
		return strings.HasPrefix(base, media[:len(media)-1])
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
	if plus := strings.LastIndexByte(media, '+'); plus > 2 && plus < len(media)-1 {
		if slash := strings.IndexByte(media[:plus-1], '/'); slash > 0 {
			return media[:slash+1], media[plus+1:]
		}
	}
	return
}
