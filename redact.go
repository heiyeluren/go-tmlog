package tmlog

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Masker 把敏感值转换为脱敏后的值。
type Masker func(string) string

// RedactPattern 是消息与字符串字段值中的敏感信息模式。
type RedactPattern struct {
	Name string
	Re   *regexp.Regexp
	Mask Masker
	// Quick 是可选的廉价预检查：返回 false 时跳过正则匹配（正则每次约数百纳秒）。
	Quick func(string) bool
}

// RedactConfig 是敏感信息脱敏配置。未配置时没有任何开销。
//
//   - Keys：按字段名脱敏（不区分大小写），值为 nil 时使用 MaskAll。只作用于强类型字段与 With 预编码字段。
//   - Patterns：按正则在**消息**与**字符串字段值**中查找并脱敏，适合 v1 风格把 kv 拼在消息里的写法。
//     正则匹配有成本，只在配置后启用；内置 RedactPhone / RedactIDCard / RedactEmail / RedactBankCard。
type RedactConfig struct {
	Keys     map[string]Masker
	Patterns []RedactPattern
}

// 内置脱敏函数。
var (
	// MaskAll 全部替换为 ******。
	MaskAll Masker = func(string) string { return "******" }
	// MaskPhone 保留前 3 后 4：138****5678。
	MaskPhone = MaskMiddle(3, 4)
	// MaskIDCard 保留前 6 后 4：110101********1234。
	MaskIDCard = MaskMiddle(6, 4)
	// MaskBankCard 保留前 4 后 4。
	MaskBankCard = MaskMiddle(4, 4)
	// MaskEmail 保留邮箱名首字符与域名：a***@example.com。
	MaskEmail Masker = func(s string) string {
		at := strings.LastIndexByte(s, '@')
		if at <= 0 {
			return MaskAll(s)
		}
		_, size := utf8.DecodeRuneInString(s)
		return s[:size] + "***" + s[at:]
	}
)

// MaskMiddle 保留前 keepLeft、后 keepRight 个字符，中间替换为 *（按字符计，支持中文）。
// 字符数不足时全部替换。
func MaskMiddle(keepLeft, keepRight int) Masker {
	return func(s string) string {
		n := utf8.RuneCountInString(s)
		if n <= keepLeft+keepRight {
			return strings.Repeat("*", n)
		}
		var b strings.Builder
		b.Grow(len(s))
		i := 0
		for _, r := range s {
			if i < keepLeft || i >= n-keepRight {
				b.WriteRune(r)
			} else {
				b.WriteByte('*')
			}
			i++
		}
		return b.String()
	}
}

// 内置模式。银行卡模式（16–19 位数字）可能误伤纳秒时间戳等长数字，按需开启。
var (
	RedactPhone = RedactPattern{"phone", regexp.MustCompile(`\b1[3-9][0-9]{9}\b`), MaskPhone,
		func(s string) bool { return hasDigitRun(s, 11) }}
	RedactIDCard = RedactPattern{"idcard", regexp.MustCompile(`\b[1-9][0-9]{5}(?:19|20)[0-9]{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12][0-9]|3[01])[0-9]{3}[0-9Xx]\b`), MaskIDCard,
		func(s string) bool { return hasDigitRun(s, 17) }}
	RedactEmail = RedactPattern{"email", regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`), MaskEmail,
		func(s string) bool { return strings.IndexByte(s, '@') >= 0 }}
	RedactBankCard = RedactPattern{"bankcard", regexp.MustCompile(`\b[1-9][0-9]{15,18}\b`), MaskBankCard,
		func(s string) bool { return hasDigitRun(s, 16) }}
)

// hasDigitRun 报告 s 中是否存在至少 n 个连续的 ASCII 数字。
func hasDigitRun(s string, n int) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= '0' && c <= '9' {
			if run++; run >= n {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

// BuiltinRedactPattern 按名称返回内置模式：phone、idcard、email、bankcard。
func BuiltinRedactPattern(name string) (RedactPattern, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "phone":
		return RedactPhone, true
	case "idcard":
		return RedactIDCard, true
	case "email":
		return RedactEmail, true
	case "bankcard":
		return RedactBankCard, true
	}
	return RedactPattern{}, false
}

type keyMask struct {
	key  string
	mask Masker
}

type redactor struct {
	keys     []keyMask
	patterns []RedactPattern
}

func newRedactor(cfg *RedactConfig) (r *redactor) {
	if cfg == nil || (len(cfg.Keys) == 0 && len(cfg.Patterns) == 0) {
		return nil
	}
	defer func() {
		if r != nil && len(r.keys) == 0 && len(r.patterns) == 0 {
			r = nil
		}
	}()
	r = &redactor{}
	for _, p := range cfg.Patterns {
		if p.Re == nil {
			continue // 没有正则的模式无法匹配，忽略
		}
		if p.Mask == nil {
			p.Mask = MaskAll
		}
		r.patterns = append(r.patterns, p)
	}
	for k, m := range cfg.Keys {
		if m == nil {
			m = MaskAll
		}
		r.keys = append(r.keys, keyMask{k, m})
	}
	return r
}

// text 在字符串中按模式脱敏；未命中时不分配内存。
func (r *redactor) text(s string) string {
	for _, p := range r.patterns {
		if p.Quick != nil && !p.Quick(s) {
			continue
		}
		if p.Re.MatchString(s) {
			s = p.Re.ReplaceAllStringFunc(s, p.Mask)
		}
	}
	return s
}

// field 返回脱敏后的字段：命中字段名时整体脱敏（转为字符串），否则对字符串值做模式脱敏。
func (r *redactor) field(f Field) Field {
	for _, km := range r.keys {
		if strings.EqualFold(km.key, f.Key) {
			if f.Type == skipType {
				return f
			}
			return String(f.Key, km.mask(fieldString(f)))
		}
	}
	if f.Type == StringType && len(r.patterns) > 0 {
		f.Str = r.text(f.Str)
	}
	return f
}

// fieldString 把任意字段值转为字符串（用于脱敏）。
func fieldString(f Field) string {
	switch f.Type {
	case StringType:
		return f.Str
	case ErrorType, StringerType, AnyType:
		return safeString(f)
	}
	return string(appendKVValue(nil, f))
}
