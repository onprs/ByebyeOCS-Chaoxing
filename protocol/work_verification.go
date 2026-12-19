package protocol

import (
	"strings"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

// WorkControlFailureFromHTML 检查原始 HTML 页面题目区域外是否存在验证码或错误通知控件（纯离线）。
func WorkControlFailureFromHTML(payload []byte) *Error {
	return workControlFailure(htmlx.Parse(payload))
}

// workControlFailure 只识别题目区域外的验证控件与明确错误通知。
func workControlFailure(root *htmlx.Node) *Error {
	var found *Error
	root.Walk(func(node *htmlx.Node) bool {
		if found != nil || node.HasClass("singleQuesId") || node.Tag == "script" || node.Tag == "style" {
			return false
		}
		if _, hidden := node.Attrs["hidden"]; hidden {
			return false
		}
		style := strings.ToLower(strings.Join(strings.Fields(node.Attr("style")), ""))
		if strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden") ||
			strings.EqualFold(node.Attr("type"), "hidden") {
			return false
		}
		if node.Attr("role") == "alert" {
			if failure := ClassifyWorkMessage(htmlx.NodeText(node)); failure != nil {
				found = failure
				return false
			}
		}
		switch node.Tag {
		case "input", "iframe", "div", "canvas", "img":
			marker := strings.ToLower(node.Attr("id") + " " + node.Attr("name") + " " + node.Attr("class"))
			marker = strings.NewReplacer("_", "", "-", "").Replace(marker)
			challenge := strings.Contains(marker, "captcha") || strings.Contains(marker, "verifycode") || strings.Contains(marker, "validatecode")
			if node.Tag == "iframe" && strings.Contains(strings.ToLower(node.Attr("src")), "captcha") {
				challenge = true
			}
			if challenge {
				found = Fail(FailureVerificationNeeded, CodeVerificationRequired, "平台要求验证，已停止测验操作")
				return false
			}
		}
		return true
	})
	return found
}
