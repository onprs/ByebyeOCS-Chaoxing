package protocol

import (
	"html"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var workAnswerPrefix = regexp.MustCompile(`(?i)^(?:答案|正确答案|answer)\s*[:：]\s*`)

func answerText(value string) string {
	return strings.Join(strings.Fields(html.UnescapeString(strings.TrimSpace(value))), " ")
}

// MapWorkAnswer 只接受无歧义的选项标签、完整选项文本或对应题型的标准答案。
// 选项的排序和原始值来自当前平台试卷，不使用相似度匹配或随机兜底。
func MapWorkAnswer(question WorkQuestion, raw string) (WorkAnswer, error) {
	result := WorkAnswer{QuestionID: question.ID}
	raw = strings.TrimSpace(workAnswerPrefix.ReplaceAllString(strings.TrimSpace(raw), ""))
	if question.ID == "" || raw == "" || !utf8.ValidString(raw) || len(raw) > 32768 ||
		strings.IndexFunc(raw, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r' }) >= 0 {
		return result, Fail(FailureAnswerUnavailable, CodeWorkAnswerUnavailable, "题目没有可填写的有效答案")
	}
	switch question.Type {
	case "single":
		value, ok := matchWorkOption(question.Options, raw)
		if !ok {
			return result, Fail(FailureAnswerUnavailable, CodeWorkAnswerUnavailable, "单选答案无法唯一对应平台选项")
		}
		result.Values = []string{value}
	case "multiple":
		values, ok := matchMultipleOptions(question.Options, raw)
		if !ok {
			return result, Fail(FailureAnswerUnavailable, CodeWorkAnswerUnavailable, "多选答案无法完整对应平台选项")
		}
		result.Values = values
	case "judgement":
		value, ok := judgementValue(raw)
		if !ok {
			if matched, found := matchWorkOption(question.Options, raw); found {
				result.Values = []string{matched}
				return result, nil
			}
			return result, Fail(FailureAnswerUnavailable, CodeWorkAnswerUnavailable, "判断答案无法识别")
		}
		if len(question.Options) == 0 {
			result.Values = []string{value}
			return result, nil
		}
		matches := []string{}
		for _, option := range question.Options {
			fromValue, valueOK := judgementValue(option.Value)
			fromText, textOK := judgementValue(option.Text)
			if valueOK && textOK && fromValue != fromText {
				return result, Fail(FailureInvalidTask, CodeInvalidTask, "判断选项内容与平台值不一致")
			}
			if (valueOK && fromValue == value) || (textOK && fromText == value) {
				matches = append(matches, option.Value)
			}
		}
		if len(matches) != 1 {
			return result, Fail(FailureAnswerUnavailable, CodeWorkAnswerUnavailable, "判断答案无法唯一对应平台选项")
		}
		result.Values = matches
	case "shortanswer":
		result.Values = []string{raw}
	case "completion":
		if question.Blanks < 1 || question.Blanks > 64 {
			return result, Fail(FailureInvalidTask, CodeInvalidTask, "填空题的空格数量不明确")
		}
		values, ok := splitCompletionValues(question, raw)
		if !ok || len(values) != question.Blanks {
			return result, Fail(FailureAnswerUnavailable, CodeWorkAnswerUnavailable, "填空答案数量与平台空格数量不一致")
		}
		for i, value := range values {
			values[i] = strings.TrimSpace(value)
			if values[i] == "" {
				return result, Fail(FailureAnswerUnavailable, CodeWorkAnswerUnavailable, "填空答案存在空值")
			}
		}
		result.Values = values
	default:
		return result, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "当前题型尚不能自动填写")
	}
	return result, nil
}

func judgementValue(raw string) (string, bool) {
	switch strings.ToLower(answerText(raw)) {
	case "true", "对", "正确", "是", "√", "✓":
		return "true", true
	case "false", "错", "错误", "否", "×", "✗":
		return "false", true
	default:
		return "", false
	}
}

var (
	completionIndexPrefix  = regexp.MustCompile(`^(?:第\s*[0-9一二三四五六七八九十]+\s*空\s*[:：]\s*|空\s*[0-9]+\s*[:：]\s*|[①②③④⑤⑥⑦⑧⑨⑩]\s*)`)
	completionBlankPattern = regexp.MustCompile(`(?:_{2,}|（\s*）|\(\s*\))`)
	completionTrailingMeta = regexp.MustCompile(`\s*[（(][0-9]+(?:\.[0-9]+)?\s*分[）)]\s*$`)
)

func splitLabelledWorkAnswer(raw string) (string, string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	for _, pair := range [][2]string{{"[", "]"}, {"【", "】"}, {"(", ")"}, {"（", "）"}} {
		if strings.HasPrefix(s, pair[0]) {
			afterOpen := strings.TrimSpace(strings.TrimPrefix(s, pair[0]))
			if len(afterOpen) >= 1 && (afterOpen[0] >= 'A' && afterOpen[0] <= 'Z' || afterOpen[0] >= 'a' && afterOpen[0] <= 'z') {
				label := strings.ToUpper(afterOpen[:1])
				afterLabel := strings.TrimSpace(afterOpen[1:])
				if strings.HasPrefix(afterLabel, pair[1]) {
					rest := strings.TrimSpace(strings.TrimPrefix(afterLabel, pair[1]))
					rest = strings.TrimLeft(rest, " \t.．、:：")
					if rest != "" {
						return label, rest, true
					}
				}
			}
		}
	}
	if s[0] < 'A' || (s[0] > 'Z' && s[0] < 'a') || s[0] > 'z' {
		return "", "", false
	}
	label := strings.ToUpper(s[:1])
	rest := s[1:]
	if rest == "" {
		return "", "", false
	}
	first, size := utf8.DecodeRuneInString(rest)
	switch {
	case unicode.IsSpace(first) || strings.ContainsRune(".．、:：)）]", first):
		rest = strings.TrimSpace(rest[size:])
		rest = strings.TrimLeft(rest, " \t.．、:：")
	case first == '（' || first == '(':
	default:
		return "", "", false
	}
	if rest == "" {
		return "", "", false
	}
	return label, rest, true
}

func unwrapOuterParens(value string) string {
	value = strings.TrimSpace(value)
	for {
		if strings.HasPrefix(value, "（") && strings.HasSuffix(value, "）") {
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(value, "（"), "）"))
			if inner != "" && balancedParens(inner) {
				value = inner
				continue
			}
		}
		if strings.HasPrefix(value, "(") && strings.HasSuffix(value, ")") {
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(value, "("), ")"))
			if inner != "" && balancedParens(inner) {
				value = inner
				continue
			}
		}
		break
	}
	return value
}

func balancedParens(value string) bool {
	depth := 0
	for _, r := range value {
		switch r {
		case '(', '（', '[', '【', '{':
			depth++
		case ')', '）', ']', '】', '}':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func canonicalOptionFormula(value string) string {
	unwrapped := unwrapOuterParens(answerText(value))
	var builder strings.Builder
	for _, r := range unwrapped {
		if unicode.IsSpace(r) || r == '^' {
			continue
		}
		builder.WriteRune(unicode.ToLower(r))
	}
	return builder.String()
}

func matchBareWorkLabel(options []WorkOption, label string) (string, bool) {
	value := ""
	count := 0
	for _, option := range options {
		if strings.EqualFold(strings.TrimSpace(option.Label), label) {
			value = option.Value
			count++
		}
	}
	return value, count == 1
}

func matchWorkOption(options []WorkOption, raw string) (string, bool) {
	label := strings.ToUpper(strings.TrimSpace(raw))
	matched := []string{}
	for _, option := range options {
		if strings.ToUpper(option.Label) == label && option.Label != "" {
			matched = append(matched, option.Value)
		}
	}
	if len(matched) > 0 {
		return matched[0], len(matched) == 1
	}
	for _, option := range options {
		if answerText(option.Text) == answerText(raw) && option.Text != "" {
			matched = append(matched, option.Value)
		}
	}
	if len(matched) == 0 {
		if prefLabel, prefBody, ok := splitLabelledWorkAnswer(raw); ok {
			labelValue, labelKnown := matchBareWorkLabel(options, prefLabel)
			restRaw := unwrapOuterParens(prefBody)
			for _, option := range options {
				text := option.Text
				if optLabel, optBody, hasOptPrefix := splitLabelledWorkAnswer(text); hasOptPrefix && (strings.EqualFold(optLabel, option.Label) || strings.EqualFold(optLabel, option.Value)) {
					text = optBody
				}
				equal := answerText(text) == answerText(prefBody) || answerText(text) == answerText(restRaw)
				if !equal && canonicalOptionFormula(text) != "" && canonicalOptionFormula(text) == canonicalOptionFormula(restRaw) {
					uniqueFormula := true
					targetFormula := canonicalOptionFormula(restRaw)
					for _, other := range options {
						if other.Value != option.Value && canonicalOptionFormula(other.Text) == targetFormula {
							uniqueFormula = false
							break
						}
					}
					equal = uniqueFormula
				}
				if wanted, ok := judgementValue(restRaw); ok {
					if actual, known := judgementValue(text); known {
						equal = actual == wanted
					}
				}
				if equal && labelKnown && labelValue == option.Value {
					matched = append(matched, option.Value)
				}
			}
		}
	}
	if len(matched) != 1 {
		return "", false
	}
	return matched[0], true
}

func splitOutsideParens(raw string, isSep func(rune) bool) []string {
	var parts []string
	var cur strings.Builder
	depth := 0
	for _, r := range raw {
		switch r {
		case '(', '（', '[', '【', '{':
			depth++
			cur.WriteRune(r)
		case ')', '）', ']', '】', '}':
			if depth > 0 {
				depth--
			}
			cur.WriteRune(r)
		default:
			if depth == 0 && isSep(r) {
				parts = append(parts, cur.String())
				cur.Reset()
				continue
			}
			cur.WriteRune(r)
		}
	}
	parts = append(parts, cur.String())
	return parts
}

func extractStemBlankPrefixes(title string, blanks int) []string {
	if blanks <= 1 || strings.TrimSpace(title) == "" {
		return nil
	}
	cleanedTitle := strings.TrimSpace(completionTrailingMeta.ReplaceAllString(strings.TrimSpace(title), ""))
	var segments []string
	if matches := completionBlankPattern.FindAllStringIndex(cleanedTitle, -1); len(matches) == blanks {
		prev := 0
		for _, loc := range matches {
			segments = append(segments, cleanedTitle[prev:loc[0]])
			prev = loc[1]
		}
	} else {
		clauseParts := strings.FieldsFunc(cleanedTitle, func(r rune) bool {
			return strings.ContainsRune("，,；;。：:？?!！\n", r)
		})
		nonEmpty := make([]string, 0, len(clauseParts))
		for _, item := range clauseParts {
			if strings.TrimSpace(item) != "" {
				nonEmpty = append(nonEmpty, item)
			}
		}
		if len(nonEmpty) >= blanks {
			segments = nonEmpty[len(nonEmpty)-blanks:]
		}
	}
	if len(segments) != blanks {
		return nil
	}
	prefixes := make([]string, blanks)
	for i, seg := range segments {
		seg = strings.TrimSpace(seg)
		if idx := strings.LastIndexAny(seg, "，,；;。：:？?!！\n"); idx >= 0 {
			seg = strings.TrimSpace(seg[idx+1:])
		}
		for _, lead := range []string{"其中", "则", "分别为", "分为", "是"} {
			if strings.HasPrefix(seg, lead) && len(seg) > len(lead) {
				trimmed := strings.TrimSpace(strings.TrimPrefix(seg, lead))
				if trimmed != "" {
					seg = trimmed
				}
			}
		}
		if len([]rune(seg)) >= 2 && len([]rune(seg)) <= 16 {
			prefixes[i] = seg
		}
	}
	return prefixes
}

func normalizeCompletionParts(parts []string, prefixes []string, trimTrailingPeriod bool) ([]string, bool) {
	out := make([]string, len(parts))
	for i, part := range parts {
		v := strings.TrimSpace(part)
		if stripped := strings.TrimSpace(completionIndexPrefix.ReplaceAllString(v, "")); stripped != "" {
			v = stripped
		}
		if i == len(parts)-1 && trimTrailingPeriod {
			v = strings.TrimSpace(strings.TrimSuffix(v, "。"))
		}
		if i < len(prefixes) && prefixes[i] != "" && strings.HasPrefix(v, prefixes[i]) {
			rest := strings.TrimSpace(strings.TrimPrefix(v, prefixes[i]))
			if rest != "" {
				v = rest
			}
		}
		if strings.ContainsAny(v, "\r\n") || v == "" {
			return nil, false
		}
		out[i] = v
	}
	return out, true
}

func splitCompletionValues(question WorkQuestion, raw string) ([]string, bool) {
	if question.Blanks == 1 {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
			return nil, false
		}
		return []string{trimmed}, true
	}
	if strings.Contains(raw, "#") {
		parts := strings.Split(raw, "#")
		if len(parts) != question.Blanks {
			return nil, false
		}
		return normalizeCompletionParts(parts, nil, false)
	}
	prefixes := extractStemBlankPrefixes(question.Title, question.Blanks)
	separators := []func(rune) bool{
		func(r rune) bool { return r == '\n' },
		func(r rune) bool { return r == '；' || r == ';' },
		func(r rune) bool { return r == '、' },
		func(r rune) bool { return r == '，' || r == ',' },
	}
	for _, sep := range separators {
		parts := splitOutsideParens(strings.ReplaceAll(raw, "\r\n", "\n"), sep)
		if len(parts) == question.Blanks {
			if cleaned, ok := normalizeCompletionParts(parts, prefixes, true); ok {
				return cleaned, true
			}
		}
	}
	if question.Blanks == 2 {
		trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "。"))
		for _, conj := range []string{"和", "与"} {
			if strings.Count(trimmed, conj) == 1 {
				left, right, _ := strings.Cut(trimmed, conj)
				if cleaned, ok := normalizeCompletionParts([]string{left, right}, prefixes, true); ok {
					return cleaned, true
				}
			}
		}
	}
	return nil, false
}

func matchMultipleOptions(options []WorkOption, raw string) ([]string, bool) {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return strings.ContainsRune("#、,，;；|/\n\r", r)
	})
	if len(parts) == 1 {
		compact := strings.ToUpper(strings.TrimSpace(parts[0]))
		allLabels := len(compact) > 1
		for _, r := range compact {
			if r < 'A' || r > 'Z' {
				allLabels = false
				break
			}
			found := false
			for _, option := range options {
				if option.Label == string(r) {
					found = true
					break
				}
			}
			allLabels = allLabels && found
		}
		if allLabels {
			parts = make([]string, 0, len(compact))
			for _, r := range compact {
				parts = append(parts, string(r))
			}
		}
	}
	selected := map[string]bool{}
	for _, part := range parts {
		value, ok := matchWorkOption(options, part)
		if !ok || value == "" {
			return nil, false
		}
		selected[value] = true
	}
	if len(selected) == 0 {
		return nil, false
	}
	result := make([]string, 0, len(selected))
	for _, option := range options {
		if selected[option.Value] {
			result = append(result, option.Value)
		}
	}
	return result, len(result) == len(selected)
}
