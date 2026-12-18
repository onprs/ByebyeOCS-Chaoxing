package protocol

import (
	"strings"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

func workClosedMessage(value string) bool {
	text := strings.NewReplacer(" ", "", "\n", "", "，", "", ",", "", "（", "", "）", "", "(", "", ")", "").Replace(htmlx.CleanText(value))
	for _, marker := range []string{"已截止不能作答", "已截止不可作答", "不允许作答", "当前不可作答", "作业已截止", "测验已截止", "作业已关闭", "测验已关闭", "作业未开放", "测验未开放"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// workClosedControlFailure 只读取题目区域之外可见的状态文字；截止后保留表单也不能继续取答案。
func workClosedControlFailure(root *htmlx.Node) *Failure {
	var found *Failure
	root.Walk(func(node *htmlx.Node) bool {
		if found != nil || node.HasClass("singleQuesId") || node.Tag == "script" || node.Tag == "style" || node.Tag == "template" {
			return false
		}
		if _, hidden := node.Attrs["hidden"]; hidden {
			return false
		}
		style := strings.ToLower(strings.Join(strings.Fields(node.Attr("style")), ""))
		if strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden") || strings.EqualFold(node.Attr("type"), "hidden") {
			return false
		}
		if node.Tag == "span" || node.Tag == "p" || node.Tag == "div" || node.Attr("role") == "alert" {
			leaf := true
			for _, child := range node.Children {
				if child.Tag != "#text" && child.Tag != "#comment" && child.Tag != "br" {
					leaf = false
					break
				}
			}
			// 只检查文字叶节点，隐藏模板和题目祖先均不参与判定。
			if leaf && workClosedMessage(htmlx.NodeText(node)) {
				found = Fail(FailurePlatformClosed, "测验已截止或当前不可作答")
				return false
			}
		}
		return true
	})
	return found
}
