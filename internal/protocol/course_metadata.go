package protocol

import (
	"html"
	"net/url"
	"strings"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

type courseListMetadata struct {
	Title    string
	Teacher  string
	CoverURL string
	// Closed 表示平台课程列表把该课程标记为“课程已结束”。
	Closed bool
}

// parseCourseMetadata 以单门课程容器中的稳定入口关联封面，避免重复链接或缺图造成位置错配。
func (p *Platform) parseCourseMetadata(root *htmlx.Node) map[string]courseListMetadata {
	metadata := map[string]courseListMetadata{}
	root.Walk(func(row *htmlx.Node) bool {
		if !row.HasClass("course") {
			return true
		}
		keys := map[string]bool{}
		item := courseListMetadata{}
		row.Walk(func(node *htmlx.Node) bool {
			if link := courseLinkPattern.FindString(node.Attr("href")); link != "" {
				if target, err := url.Parse(html.UnescapeString(link)); err == nil {
					query := target.Query()
					if isDigits(query.Get("courseid")) && isDigits(query.Get("clazzid")) && isDigits(query.Get("cpi")) {
						keys[query.Get("courseid")+"/"+query.Get("clazzid")+"/"+query.Get("cpi")] = true
					}
				}
			}
			if node.HasClass("not-open-tip") {
				item.Closed = true
			}
			for _, class := range strings.Fields(node.Attr("class")) {
				if strings.HasPrefix(class, "course-name") && item.Title == "" {
					item.Title = strings.TrimSpace(node.Attr("title"))
					if item.Title == "" {
						item.Title = strings.TrimSpace(htmlx.NodeText(node))
					}
				}
				if node.Tag == "p" && class == "color3" && item.Teacher == "" {
					item.Teacher = strings.TrimSpace(node.Attr("title"))
					if item.Teacher == "" {
						item.Teacher = strings.TrimSpace(htmlx.NodeText(node))
					}
				}
			}
			if node.HasClass("course-cover") {
				node.Walk(func(image *htmlx.Node) bool {
					if image.Tag == "img" && item.CoverURL == "" {
						for _, attr := range []string{"data-original", "data-src", "src"} {
							if source := p.normalizeCoverURL(image.Attr(attr)); source != "" {
								item.CoverURL = source
								break
							}
						}
					}
					return true
				})
			}
			return true
		})
		if len(keys) == 1 {
			for key := range keys {
				if previous, exists := metadata[key]; exists && previous != item {
					// 重复容器信息冲突时丢弃封面关联，名称仍由列表的严格匹配兜底。
					item.CoverURL = ""
				}
				metadata[key] = item
			}
		}
		return false
	})
	return metadata
}
