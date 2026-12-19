package secretfont

import (
	"bytes"
	"strings"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
	xhtml "golang.org/x/net/html"
)

// HTMLDecodeResult 表示对完整 HTML 文档执行离线密文字体解码后的结果。
type HTMLDecodeResult struct {
	HTML          string `json:"html"`
	VisibleText   string `json:"visible_text"`
	HadFont       bool   `json:"had_font"`
	ResolvedCount int    `json:"resolved_count"`
	EmptyCount    int    `json:"empty_count"`
}

// DecodeHTML 对完整 HTML 页面执行纯离线密文字体还原，输出重写后的 HTML 与可见纯文本。
// 当页面不包含内嵌字体样式时原样返回，HadFont 为 false。
func DecodeHTML(payload []byte, ref *Reference) (HTMLDecodeResult, error) {
	if secretFontStyleBlock(payload) == nil {
		return HTMLDecodeResult{
			HTML:        string(payload),
			VisibleText: htmlx.NodeText(htmlx.Parse(payload)),
			HadFont:     false,
		}, nil
	}
	decoder, err := NewDecoderWithReference(payload, ref)
	if err != nil {
		return HTMLDecodeResult{}, err
	}
	doc, err := xhtml.Parse(bytes.NewReader(payload))
	if err != nil {
		return HTMLDecodeResult{}, err
	}
	explicitScope := hasXHTMLClass(doc, "font-cxsecret")
	if err := rewriteXHTML(doc, decoder, !explicitScope); err != nil {
		return HTMLDecodeResult{}, err
	}
	var rendered bytes.Buffer
	if err := xhtml.Render(&rendered, doc); err != nil {
		return HTMLDecodeResult{}, err
	}
	outBytes := rendered.Bytes()
	return HTMLDecodeResult{
		HTML:          string(outBytes),
		VisibleText:   htmlx.NodeText(htmlx.Parse(outBytes)),
		HadFont:       true,
		ResolvedCount: decoder.ResolvedCount(),
		EmptyCount:    decoder.EmptyCount(),
	}, nil
}

func hasXHTMLClass(node *xhtml.Node, className string) bool {
	if node == nil {
		return false
	}
	if node.Type == xhtml.ElementNode {
		for _, attr := range node.Attr {
			if strings.EqualFold(attr.Key, "class") {
				for _, item := range strings.Fields(attr.Val) {
					if item == className {
						return true
					}
				}
			}
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if hasXHTMLClass(child, className) {
			return true
		}
	}
	return false
}

func rewriteXHTML(node *xhtml.Node, decoder *Decoder, encrypted bool) error {
	if node == nil {
		return nil
	}
	if node.Type == xhtml.ElementNode {
		tag := strings.ToLower(node.Data)
		switch tag {
		case "script", "style", "noscript", "template":
			return nil
		}
		for _, attr := range node.Attr {
			if strings.EqualFold(attr.Key, "class") {
				for _, item := range strings.Fields(attr.Val) {
					if item == "font-cxsecret" {
						encrypted = true
						break
					}
				}
			}
		}
		if encrypted {
			for i := range node.Attr {
				key := strings.ToLower(node.Attr[i].Key)
				if (key == "aria-label" || key == "title") && node.Attr[i].Val != "" {
					replaced, err := decoder.decodeText(node.Attr[i].Val)
					if err != nil {
						return err
					}
					node.Attr[i].Val = replaced
				}
			}
		}
	} else if node.Type == xhtml.TextNode && encrypted && node.Data != "" {
		replaced, err := decoder.decodeText(node.Data)
		if err != nil {
			return err
		}
		node.Data = replaced
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if err := rewriteXHTML(child, decoder, encrypted); err != nil {
			return err
		}
	}
	return nil
}
