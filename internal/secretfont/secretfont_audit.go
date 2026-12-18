package secretfont

import (
	"strconv"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

// DecodeAudit 只暴露维护计数，不返回页面文字、字体或身份信息。
type DecodeAudit struct {
	Resolved        int `json:"resolved"`
	Reference       int `json:"reference"`
	Legacy          int `json:"legacy"`
	Empty           int `json:"empty"`
	CorrectedLegacy int `json:"corrected_legacy"`
}

// AuditDecoding 对已经保存的页面执行真实解码路径，不发送网络请求。
func AuditDecoding(payload []byte, useLegacy bool) (DecodeAudit, error) {
	var report DecodeAudit
	decoder, err := NewDecoder(payload)
	if err != nil {
		return report, err
	}
	if !useLegacy {
		decoder.index = map[string]rune{}
	}
	failure := RewriteText(htmlx.Parse(payload), decoder)
	report.Resolved = len(decoder.cache)
	report.Empty = len(decoder.empty)
	for code, value := range decoder.cache {
		signature := decoder.signatures[code]
		matched := secretReferenceMatch{}
		if decoder.reference != nil {
			key := strconv.Itoa(decoder.font.unitsPerEm) + ":" + signature
			matched = decoder.reference.matchCached(decoder.outline, decoder.font.cmap[code], key)
		}
		if matched.found {
			report.Reference++
		} else {
			report.Legacy++
		}
		if previous, ok := secretFontIndex()[signature]; ok && previous != value {
			report.CorrectedLegacy++
		}
	}
	return report, failure
}
