// Package htmlx 提供标准的 HTML 文档树解析与文本提取辅助函数。
package htmlx

import (
	"bytes"
	"strings"

	xhtml "golang.org/x/net/html"
)

// Node 表示按原始子节点顺序保留文本与元素节点的 HTML 节点。
type Node struct {
	Tag      string
	Attrs    map[string]string
	Children []*Node
	Text     string
}

var blockTags = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true, "body": true, "br": true,
	"div": true, "footer": true, "h1": true, "h2": true, "h3": true, "h4": true,
	"h5": true, "h6": true, "head": true, "header": true, "html": true, "li": true,
	"main": true, "nav": true, "ol": true, "p": true, "section": true, "table": true,
	"td": true, "th": true, "title": true, "tr": true, "ul": true,
}

// IsBlockTag 判断标签名是否为块级换行分隔标签。
func IsBlockTag(tag string) bool {
	return blockTags[tag]
}

// Parse 使用标准 HTML 解析器把字节序列转换为节点树；解析异常时返回空文档节点。
func Parse(raw []byte) *Node {
	document, err := xhtml.Parse(bytes.NewReader(raw))
	if err != nil {
		return &Node{Tag: "#document"}
	}
	converted := convertNode(document)
	if converted == nil {
		return &Node{Tag: "#document"}
	}
	return converted
}

func lowerASCIIFast(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

func convertNode(node *xhtml.Node) *Node {
	var converted *Node
	switch node.Type {
	case xhtml.DocumentNode:
		converted = &Node{Tag: "#document"}
	case xhtml.ElementNode:
		converted = &Node{Tag: lowerASCIIFast(node.Data)}
		if len(node.Attr) > 0 {
			attrs := make(map[string]string, len(node.Attr))
			for _, attribute := range node.Attr {
				attrs[lowerASCIIFast(attribute.Key)] = attribute.Val
			}
			converted.Attrs = attrs
		}
	case xhtml.TextNode:
		converted = &Node{Tag: "#text", Text: node.Data}
	case xhtml.CommentNode, xhtml.DoctypeNode, xhtml.ErrorNode:
		return nil
	default:
		return nil
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if item := convertNode(child); item != nil {
			converted.Children = append(converted.Children, item)
		}
	}
	return converted
}

// Attr 返回节点指定属性的小写键值。
func (n *Node) Attr(name string) string {
	if n == nil || len(n.Attrs) == 0 {
		return ""
	}
	return n.Attrs[lowerASCIIFast(name)]
}

// HasClass 判断节点 class 列表中是否包含指定类名。
func (n *Node) HasClass(name string) bool {
	if n == nil || name == "" || len(n.Attrs) == 0 {
		return false
	}
	classes := n.Attrs["class"]
	if classes == "" {
		return false
	}
	start := 0
	for i := 0; i <= len(classes); i++ {
		if i == len(classes) || isASCIIHTMLSpace(classes[i]) {
			if i > start && classes[start:i] == name {
				return true
			}
			start = i + 1
		}
	}
	return false
}

func isASCIIHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}

// Walk 深度优先遍历当前节点及其所有后代节点。
func (n *Node) Walk(visit func(*Node) bool) {
	if n == nil {
		return
	}
	if !visit(n) {
		return
	}
	for _, child := range n.Children {
		child.Walk(visit)
	}
}

// First 返回首个满足条件的后代节点（不包括当前节点自身）。
func (n *Node) First(match func(*Node) bool) *Node {
	var found *Node
	n.Walk(func(item *Node) bool {
		if found != nil {
			return false
		}
		if item != n && match(item) {
			found = item
			return false
		}
		return true
	})
	return found
}

// FirstByClass 返回首个包含任一指定类名的后代节点。
func (n *Node) FirstByClass(names ...string) *Node {
	return n.First(func(item *Node) bool {
		for _, name := range names {
			if item.HasClass(name) {
				return true
			}
		}
		return false
	})
}

// CleanText 规范化 HTML 空白与零宽字符。
func CleanText(value string) string {
	value = strings.ReplaceAll(value, "\u00a0", " ")
	value = strings.ReplaceAll(value, "\u200b", "")
	value = strings.ReplaceAll(value, "\u200c", "")
	value = strings.ReplaceAll(value, "\u200d", "")
	return strings.Join(strings.Fields(value), " ")
}

// NodeText 收集并规范化节点及非脚本子树的可见文本。
func NodeText(n *Node) string {
	var builder strings.Builder
	appendNodeText(&builder, n)
	return CleanText(builder.String())
}

func appendNodeText(builder *strings.Builder, n *Node) {
	if n == nil || n.Tag == "script" || n.Tag == "style" || n.Tag == "noscript" || n.Tag == "template" {
		return
	}
	block := blockTags[n.Tag]
	if block {
		builder.WriteByte(' ')
	}
	builder.WriteString(n.Text)
	for _, child := range n.Children {
		appendNodeText(builder, child)
	}
	if block {
		builder.WriteByte(' ')
	}
}
