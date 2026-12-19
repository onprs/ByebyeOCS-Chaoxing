package protocol

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/onprs/ByebyeOCS-Chaoxing/internal/htmlx"
)

func isQuestionContainer(n *htmlx.Node) bool {
	return n.Tag == "div" && n.HasClass("singleQuesId")
}

func collectQuestionNodes(root *htmlx.Node) []*htmlx.Node {
	var nodes []*htmlx.Node
	root.Walk(func(n *htmlx.Node) bool {
		if n != root && isQuestionContainer(n) {
			nodes = append(nodes, n)
			return false
		}
		return true
	})
	return nodes
}

func hasAnswerTypePrefix(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "answertype")
}

func parseQuestionID(n *htmlx.Node) (string, error) {
	if !n.HasClass("singleQuesId") {
		return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题目容器结构未识别")
	}
	id := strings.TrimSpace(n.Attr("data"))
	if id == "" || !safeWorkToken(id) {
		return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题目编号结构未识别")
	}
	hasComposite := n.FirstByClass("readComprehensionQues") != nil
	mismatch := false
	lowerID := strings.ToLower(id)
	n.Walk(func(item *htmlx.Node) bool {
		if mismatch {
			return false
		}
		if item.Tag != "input" && item.Tag != "textarea" {
			return true
		}
		for _, value := range []string{item.Attr("id"), item.Attr("name")} {
			lower := strings.ToLower(strings.TrimSpace(value))
			if strings.HasPrefix(lower, "answertype") {
				suffix := strings.TrimSpace(lower[len("answertype"):])
				if suffix != "" && !strings.EqualFold(suffix, id) {
					mismatch = true
					return false
				}
				continue
			}
			if !strings.HasPrefix(lower, "answer") || strings.HasPrefix(lower, "answercheck") {
				continue
			}
			rest := strings.TrimPrefix(lower, "answereditor")
			if rest == lower {
				rest = strings.TrimPrefix(lower, "answer")
			}
			if rest == "" || rest[0] < '0' || rest[0] > '9' {
				continue
			}
			if !strings.HasPrefix(rest, lowerID) {
				mismatch = true
				return false
			}
			tail := rest[len(lowerID):]
			if tail != "" && !isDigits(tail) && !(hasComposite && safeWorkToken(tail)) {
				mismatch = true
				return false
			}
		}
		return true
	})
	if mismatch {
		return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题目编号与表单不一致")
	}
	return id, nil
}

var (
	optionPrefix     = regexp.MustCompile(`^([A-Za-z])[、.．:：)）]\s*`)
	typeLabelPattern = regexp.MustCompile(`(单选题|单项选择题|多选题|多项选择题|判断题|填空题|简答题|名词解释|论述题|计算题)`)
)

// ContainsPrivateUse 判断文本是否包含 Unicode 私用区码点（常见于混淆字体未解码文本）。
func ContainsPrivateUse(value string) bool {
	for _, r := range value {
		if r >= 0xE000 && r <= 0xF8FF || r >= 0xF0000 && r <= 0xFFFFD || r >= 0x100000 && r <= 0x10FFFD {
			return true
		}
	}
	return false
}

func safeWorkToken(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func isContentEditable(n *htmlx.Node) bool {
	value, exists := n.Attrs["contenteditable"]
	if !exists {
		return false
	}
	return value == "" || strings.EqualFold(value, "true") || strings.EqualFold(value, "plaintext-only")
}

type workType struct {
	Code string
	Kind string
}

func parseQuestionType(n *htmlx.Node) (workType, error) {
	var typeNode *htmlx.Node
	if n.HasClass("TiMu") && isTypeCode(n.Attr("data")) {
		typeNode = n
	} else {
		n.Walk(func(item *htmlx.Node) bool {
			if typeNode != nil {
				return false
			}
			if item == n {
				return true
			}
			if item.Tag == "div" && item.HasClass("TiMu") && isTypeCode(item.Attr("data")) {
				typeNode = item
				return false
			}
			return true
		})
	}
	if typeNode == nil {
		return workType{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题型结构未识别")
	}
	code := strings.TrimSpace(typeNode.Attr("data"))
	kind, err := workTypeFromCode(code)
	if err != nil {
		return workType{}, err
	}
	var fromInput string
	n.Walk(func(item *htmlx.Node) bool {
		if fromInput != "" || item.Tag != "input" {
			return fromInput == ""
		}
		for _, value := range []string{item.Attr("id"), item.Attr("name")} {
			if !hasAnswerTypePrefix(value) {
				continue
			}
			fromInput = strings.TrimSpace(item.Attr("value"))
			return false
		}
		return true
	})
	if fromInput != "" && fromInput != code {
		return workType{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题型与表单不一致")
	}
	for _, attribute := range []string{"typename", "data-type", "data-typename"} {
		if candidate := strings.TrimSpace(n.Attr(attribute)); candidate != "" {
			if mapped, err := workTypeFromLabel(candidate); err == nil && !workTypeLabelCompatible(code, mapped) {
				return workType{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题型与标签不一致")
			}
		}
	}
	labelNode := n.FirstByClass("newZy_TItle", "mark_name", "question-type", "type-tag")
	if labelNode != nil {
		if mapped, err := workTypeFromLabel(htmlx.NodeText(labelNode)); err == nil && !workTypeLabelCompatible(code, mapped) {
			return workType{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题型与标签不一致")
		}
	}
	return kind, nil
}

func isTypeCode(value string) bool {
	value = strings.TrimSpace(value)
	return len(value) == 1 && value[0] >= '0' && value[0] <= '7'
}

func workTypeFromCode(code string) (workType, error) {
	switch strings.TrimSpace(code) {
	case "0":
		return workType{Code: "0", Kind: "single"}, nil
	case "1":
		return workType{Code: "1", Kind: "multiple"}, nil
	case "2":
		return workType{Code: "2", Kind: "completion"}, nil
	case "3":
		return workType{Code: "3", Kind: "judgement"}, nil
	case "4", "5", "6", "7":
		return workType{Code: strings.TrimSpace(code), Kind: "shortanswer"}, nil
	}
	return workType{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题型代码未识别")
}

func workTextAnswerCode(code string) bool {
	return len(code) == 1 && code[0] >= '4' && code[0] <= '7'
}

func workTypeLabelCompatible(code string, mapped workType) bool {
	if mapped.Code == code {
		return true
	}
	return workTextAnswerCode(code) && workTextAnswerCode(mapped.Code)
}

func workTypeFromLabel(value string) (workType, error) {
	value = htmlx.CleanText(value)
	switch {
	case strings.Contains(value, "多选") || strings.Contains(value, "多项选择"):
		return workType{Code: "1", Kind: "multiple"}, nil
	case strings.Contains(value, "判断"):
		return workType{Code: "3", Kind: "judgement"}, nil
	case strings.Contains(value, "填空"):
		return workType{Code: "2", Kind: "completion"}, nil
	case strings.Contains(value, "单选") || strings.Contains(value, "单项选择"):
		return workType{Code: "0", Kind: "single"}, nil
	case strings.Contains(value, "名词解释"):
		return workType{Code: "5", Kind: "shortanswer"}, nil
	case strings.Contains(value, "论述"):
		return workType{Code: "6", Kind: "shortanswer"}, nil
	case strings.Contains(value, "计算"):
		return workType{Code: "7", Kind: "shortanswer"}, nil
	case strings.Contains(value, "简答"):
		return workType{Code: "4", Kind: "shortanswer"}, nil
	}
	if match := typeLabelPattern.FindString(value); match != "" {
		return workTypeFromLabel(match)
	}
	return workType{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题型标签未识别")
}

func parseQuestionTitle(n *htmlx.Node) (string, error) {
	node := n.FirstByClass("Zy_TItle")
	if node == nil {
		return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题干结构未识别")
	}
	title := htmlx.NodeText(node)
	if len(title) > 16384 {
		return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验题干内容超出限制")
	}
	return title, nil
}

func parseWorkOptions(n *htmlx.Node, questionID string, kind string) ([]WorkOption, error) {
	var candidates []*htmlx.Node
	n.Walk(func(item *htmlx.Node) bool {
		if item == n {
			return true
		}
		if isOptionCandidate(item) {
			candidates = append(candidates, item)
			return false
		}
		return true
	})
	candidates = outermostNodes(candidates)
	if kind == "completion" || kind == "shortanswer" {
		if len(candidates) != 0 {
			return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "主观题或填空题结构发生变化")
		}
		return nil, nil
	}
	if len(candidates) == 0 {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验选项结构未识别")
	}
	if len(candidates) > 26 {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验选项数量超出限制")
	}
	options := make([]WorkOption, 0, len(candidates))
	seen := map[string]bool{}
	for _, candidate := range candidates {
		option, err := parseWorkOption(candidate)
		if err != nil {
			return nil, err
		}
		if seen[option.Value] {
			return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验选项提交值重复")
		}
		seen[option.Value] = true
		options = append(options, option)
	}
	if len(options) < 2 {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验选项数量不足")
	}
	if kind == "judgement" && len(options) != 2 {
		return nil, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "判断题选项数量异常")
	}
	return options, nil
}

func isOptionCandidate(n *htmlx.Node) bool {
	if n.Tag == "li" || n.HasClass("answerBg") || n.HasClass("more-choose-item") {
		if n.HasClass("answerBg") || n.HasClass("more-choose-item") {
			return true
		}
		return n.First(func(item *htmlx.Node) bool {
			if item == n {
				return false
			}
			if item.HasClass("num_option") || item.HasClass("num_option_dx") || item.Tag == "em" && item.Attr("id-param") != "" {
				return true
			}
			return item.Tag == "input" && (strings.EqualFold(item.Attr("type"), "radio") ||
				strings.EqualFold(item.Attr("type"), "checkbox")) && strings.HasPrefix(strings.ToLower(item.Attr("name")), "answer")
		}) != nil
	}
	return false
}

func outermostNodes(nodes []*htmlx.Node) []*htmlx.Node {
	result := make([]*htmlx.Node, 0, len(nodes))
	for _, node := range nodes {
		nested := false
		for _, other := range nodes {
			if other != node && nodeIsDescendant(node, other) {
				nested = true
				break
			}
		}
		if !nested {
			result = append(result, node)
		}
	}
	return result
}

func nodeIsDescendant(node, ancestor *htmlx.Node) bool {
	found := false
	ancestor.Walk(func(item *htmlx.Node) bool {
		if found {
			return false
		}
		if item == node {
			found = true
			return false
		}
		return true
	})
	return found
}

func parseWorkOption(n *htmlx.Node) (WorkOption, error) {
	var input *htmlx.Node
	n.Walk(func(item *htmlx.Node) bool {
		if input != nil {
			return false
		}
		if item.Tag == "input" && (strings.EqualFold(item.Attr("type"), "radio") ||
			strings.EqualFold(item.Attr("type"), "checkbox")) {
			if strings.HasPrefix(strings.ToLower(item.Attr("name")), "answer") {
				input = item
				return false
			}
		}
		return true
	})
	marker := n.First(func(item *htmlx.Node) bool {
		if item == n {
			return false
		}
		return item.HasClass("num_option") || item.HasClass("num_option_dx") ||
			item.Tag == "em" && item.Attr("id-param") != ""
	})
	inputValue := ""
	if input != nil {
		inputValue = strings.TrimSpace(input.Attr("value"))
	}
	markerValue := ""
	label := ""
	if marker != nil {
		label = htmlx.NodeText(marker)
		markerValue = strings.TrimSpace(marker.Attr("data"))
		if markerValue == "" {
			markerValue = strings.TrimSpace(marker.Attr("id-param"))
		}
	}
	if inputValue != "" && markerValue != "" && inputValue != markerValue {
		return WorkOption{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验选项提交值不一致")
	}
	value := inputValue
	if value == "" {
		value = markerValue
	}
	text := htmlx.CleanText(n.Attr("aria-label"))
	fromAria := text != ""
	if text == "" {
		text = htmlx.NodeText(n)
	}
	if value == "" {
		return WorkOption{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验选项缺少平台提交值")
	}
	value = htmlx.CleanText(value)
	if len(value) > 128 {
		return WorkOption{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验选项提交值超出限制")
	}
	label = htmlx.CleanText(label)
	if label == "" {
		if len(value) == 1 && value[0] >= 'A' && value[0] <= 'Z' {
			label = value
		} else if strings.EqualFold(value, "true") {
			label = "正确"
		} else if strings.EqualFold(value, "false") {
			label = "错误"
		}
	}
	text = stripOptionText(text, label, marker != nil && !fromAria)
	if strings.HasSuffix(text, "选择") {
		text = strings.TrimSpace(strings.TrimSuffix(text, "选择"))
	}
	if text == "" {
		text = label
	}
	if len(label) > 128 || len(text) > 4096 {
		return WorkOption{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验选项内容超出限制")
	}
	return WorkOption{Label: label, Value: value, Text: text}, nil
}

func stripOptionText(text, label string, stripAlways bool) string {
	text = htmlx.CleanText(text)
	if label != "" && strings.HasPrefix(text, label) {
		rawRest := strings.TrimPrefix(text, label)
		rest := strings.TrimSpace(rawRest)
		if rest == "" {
			return ""
		}
		hadSeparator := rawRest != "" && (isWorkSpace(rawRest[0]) || strings.ContainsRune("、.．:：)）]】", rune(rawRest[0])))
		if stripAlways || hadSeparator {
			if strings.ContainsRune("、.．:：)）]】", rune(rest[0])) {
				rest = strings.TrimSpace(rest[1:])
			}
			text = rest
		}
	}
	if match := optionPrefix.FindStringSubmatch(text); len(match) == 2 {
		text = strings.TrimSpace(text[len(match[0]):])
	}
	return text
}

func isWorkSpace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\r' || value == '\n'
}

type workBlankPlan struct {
	Count  int
	Style  string
	Fields []string
}

func workBlankField(name, lowerID string) (int, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" || lowerID == "" {
		return 0, false
	}
	for _, prefix := range []string{"answereditor", "answer"} {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		rest := strings.TrimPrefix(lower, prefix)
		if rest == lowerID {
			return 0, true
		}
		if !strings.HasPrefix(rest, lowerID) {
			return 0, false
		}
		suffix := strings.TrimPrefix(rest, lowerID)
		if suffix == "" {
			return 0, true
		}
		if !isDigits(suffix) {
			return 0, false
		}
		index, err := strconv.Atoi(suffix)
		if err != nil || index <= 0 || index > 20 {
			return 0, false
		}
		return index, true
	}
	return 0, false
}

func parseWorkBlanks(question *htmlx.Node, form *htmlx.Node, questionID, kind string) (workBlankPlan, error) {
	if kind != "completion" {
		return workBlankPlan{}, nil
	}
	lowerID := strings.ToLower(questionID)
	size := 0
	if form != nil {
		form.Walk(func(item *htmlx.Node) bool {
			if item.Tag != "input" || strings.ToLower(strings.TrimSpace(item.Attr("name"))) != "tiankongsize"+lowerID {
				return true
			}
			if parsed, err := strconv.Atoi(strings.TrimSpace(item.Attr("value"))); err == nil && parsed > 0 {
				size = parsed
			}
			return false
		})
	}
	numbered := map[int]string{}
	plain := make([]string, 0, 2)
	maxIndex := 0
	mobileBlanks := 0
	var conflict *Error
	question.Walk(func(item *htmlx.Node) bool {
		if conflict != nil {
			return false
		}
		if item.Tag != "input" && item.Tag != "textarea" && !isContentEditable(item) {
			return true
		}
		if item.HasClass("blankInp2") {
			mobileBlanks++
		}
		name := strings.TrimSpace(item.Attr("name"))
		index, matched := workBlankField(name, lowerID)
		if !matched {
			index, matched = workBlankField(item.Attr("id"), lowerID)
			if !matched {
				return true
			}
			name = ""
		}
		if index == 0 {
			plain = append(plain, name)
			return true
		}
		if index > maxIndex {
			maxIndex = index
		}
		if current, exists := numbered[index]; exists && current != name {
			conflict = Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题空位字段不一致")
			return false
		}
		numbered[index] = name
		return true
	})
	if conflict != nil {
		return workBlankPlan{}, conflict
	}
	if list := question.First(func(item *htmlx.Node) bool { return item.HasClass("blankList2") }); list != nil {
		count := 0
		for _, child := range list.Children {
			if child.Tag == "li" {
				count++
			}
		}
		if count > 0 {
			mobileBlanks = count
		}
	}
	if size == 0 && maxIndex == 0 && mobileBlanks == 0 && len(plain) == 0 && len(numbered) == 0 {
		return workBlankPlan{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题缺少可识别的作答空位")
	}
	if size > 0 && maxIndex > 0 && size != maxIndex {
		return workBlankPlan{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题空位数量与表单不一致")
	}
	if size > 0 && mobileBlanks > 0 && size != mobileBlanks {
		return workBlankPlan{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题空位数量与页面不一致")
	}
	if len(plain) > 0 && (len(numbered) > 0 || maxIndex > 0) {
		return workBlankPlan{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题空位字段不一致")
	}
	count := max(size, maxIndex, mobileBlanks, len(plain), len(numbered))
	if count == 0 {
		return workBlankPlan{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题缺少可识别的作答空位")
	}
	if count > 20 {
		return workBlankPlan{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题空位数量超出限制")
	}
	plan := workBlankPlan{Count: count, Style: "indexed"}
	if len(plain) > 0 {
		if len(plain) != count {
			return workBlankPlan{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题空位数量与表单不一致")
		}
		plan.Fields = plain
		if count == 1 {
			plan.Style = "single"
		}
	} else {
		plan.Fields = make([]string, 0, count)
		for index := 1; index <= count; index++ {
			plan.Fields = append(plan.Fields, numbered[index])
		}
	}
	for _, name := range plan.Fields {
		if name == "" {
			return workBlankPlan{}, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "填空题空位字段未识别")
		}
	}
	return plan, nil
}

func workAnswerFieldName(name, lowerID string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" || lowerID == "" {
		return false
	}
	return lower == "answer"+lowerID || lower == "answereditor"+lowerID
}

func workDisabledContainers(root *htmlx.Node) map[*htmlx.Node]bool {
	disabled := map[*htmlx.Node]bool{}
	var walk func(*htmlx.Node, bool)
	walk = func(node *htmlx.Node, inherited bool) {
		current := inherited
		if node.Tag == "fieldset" {
			if _, ok := node.Attrs["disabled"]; ok {
				current = true
			}
		}
		if current {
			disabled[node] = true
		}
		for _, child := range node.Children {
			walk(child, current)
		}
	}
	walk(root, false)
	return disabled
}

func parseWorkAnswerField(question *htmlx.Node, questionID string, disabled map[*htmlx.Node]bool) (string, error) {
	lowerID := strings.ToLower(questionID)
	fields := map[string]bool{}
	blocked := 0
	requiredUpload := false
	question.Walk(func(item *htmlx.Node) bool {
		if requiredUpload {
			return false
		}
		kind := strings.ToLower(strings.TrimSpace(item.Attr("type")))
		if item.Tag == "input" && kind == "file" {
			_, required := item.Attrs["required"]
			if required || strings.EqualFold(strings.TrimSpace(item.Attr("aria-required")), "true") {
				requiredUpload = true
			}
			return true
		}
		if item.Tag != "input" && item.Tag != "textarea" && !isContentEditable(item) {
			return true
		}
		name := strings.TrimSpace(item.Attr("name"))
		if !workAnswerFieldName(name, lowerID) {
			return true
		}
		if item.Tag != "textarea" && !isContentEditable(item) &&
			!(item.Tag == "input" && (kind == "" || kind == "text" || kind == "hidden")) {
			return true
		}
		_, ownDisabled := item.Attrs["disabled"]
		_, readonly := item.Attrs["readonly"]
		if ownDisabled || readonly || disabled[item] ||
			strings.EqualFold(strings.TrimSpace(item.Attr("aria-disabled")), "true") {
			blocked++
			return true
		}
		fields[name] = true
		return true
	})
	if requiredUpload {
		return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验主观题要求上传附件，无法按文字作答")
	}
	switch len(fields) {
	case 0:
		if blocked > 0 {
			return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验主观题作答字段不可写")
		}
		return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验主观题缺少可写入的文本字段")
	case 1:
		for name := range fields {
			return name, nil
		}
	}
	return "", Fail(FailureCapabilityMissing, CodeParseUnrecognized, "测验主观题作答字段结构不一致")
}

func extractWorkForm(root *htmlx.Node) (*htmlx.Node, url.Values, error) {
	var form *htmlx.Node
	root.Walk(func(item *htmlx.Node) bool {
		if item.Tag != "form" {
			return true
		}
		if form == nil || strings.EqualFold(item.Attr("id"), "form1") {
			form = item
		}
		if strings.EqualFold(item.Attr("id"), "form1") {
			return false
		}
		return true
	})
	if form == nil {
		return nil, nil, nil
	}
	values := url.Values{}
	form.Walk(func(item *htmlx.Node) bool {
		if item.Tag != "input" {
			return true
		}
		name := strings.TrimSpace(item.Attr("name"))
		if name == "" || len(name) > 128 {
			return true
		}
		lowerName := strings.ToLower(name)
		if strings.HasPrefix(lowerName, "answer") {
			return true
		}
		kind := strings.ToLower(strings.TrimSpace(item.Attr("type")))
		switch kind {
		case "submit", "button", "reset", "file", "image", "password":
			return true
		}
		value := item.Attr("value")
		if len(value) > 8192 {
			return true
		}
		if kind == "text" && value == "" {
			return true
		}
		values.Add(name, value)
		return true
	})
	return form, values, nil
}

func collectQuestionImageSources(n *htmlx.Node) []string {
	seen := map[string]bool{}
	var sources []string
	collect := func(node *htmlx.Node) {
		node.Walk(func(item *htmlx.Node) bool {
			if item.Tag != "img" {
				return true
			}
			source := strings.TrimSpace(item.Attr("src"))
			if source == "" || strings.HasPrefix(source, "#") ||
				strings.HasPrefix(strings.ToLower(source), "javascript:") ||
				strings.EqualFold(source, "about:blank") {
				return true
			}
			if !seen[source] {
				seen[source] = true
				sources = append(sources, source)
			}
			return true
		})
	}
	content := false
	n.Walk(func(item *htmlx.Node) bool {
		if item == n {
			return true
		}
		if item.HasClass("Zy_TItle") || item.HasClass("Py-m1-title") || item.HasClass("mark_name") ||
			item.HasClass("answer_p") || item.HasClass("after") || item.HasClass("choose-desc") {
			content = true
			collect(item)
			return false
		}
		return true
	})
	if !content {
		collect(n)
	}
	return sources
}

func hasWorkEditableControls(form *htmlx.Node) bool {
	if form == nil {
		return false
	}
	editable := false
	form.Walk(func(item *htmlx.Node) bool {
		if editable {
			return false
		}
		if item.HasClass("num_option") || item.HasClass("num_option_dx") || item.HasClass("answerBg") {
			editable = true
			return false
		}
		if item.Tag != "input" && item.Tag != "textarea" && !isContentEditable(item) {
			return true
		}
		name := strings.ToLower(strings.TrimSpace(item.Attr("name")))
		id := strings.ToLower(strings.TrimSpace(item.Attr("id")))
		if !strings.HasPrefix(name, "answer") && !strings.HasPrefix(id, "answereditor") {
			return true
		}
		if _, disabled := item.Attrs["disabled"]; disabled {
			return true
		}
		if _, readonly := item.Attrs["readonly"]; readonly {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(item.Attr("aria-disabled")), "true") {
			return true
		}
		if isContentEditable(item) {
			editable = true
			return false
		}
		kind := strings.ToLower(strings.TrimSpace(item.Attr("type")))
		if item.Tag == "textarea" || kind == "radio" || kind == "checkbox" || kind == "text" || kind == "" {
			editable = true
			return false
		}
		return true
	})
	return editable
}

func isCompositeTypeCode(value string) bool {
	switch strings.TrimSpace(value) {
	case "14", "15", "19":
		return true
	default:
		return false
	}
}

func findCompositeTypeCode(n *htmlx.Node) string {
	if n.HasClass("TiMu") && isCompositeTypeCode(n.Attr("data")) {
		return strings.TrimSpace(n.Attr("data"))
	}
	found := ""
	n.Walk(func(item *htmlx.Node) bool {
		if found != "" {
			return false
		}
		if item != n && item.Tag == "div" && item.HasClass("TiMu") && isCompositeTypeCode(item.Attr("data")) {
			found = strings.TrimSpace(item.Attr("data"))
			return false
		}
		return true
	})
	return found
}

type compositeQuestionSpec struct {
	ParentID   string
	ParentCode string
	ChildID    string
	ChildQTID  string
	ChildCode  int
	Kind       workType
	Title      string
	Options    []WorkOption
	Blanks     workBlankPlan
	AnswerName string
	ImageURLs  []string
	AudioRefs  []WorkAudioRef
}

func collectNodeImageSources(root *htmlx.Node, skip func(*htmlx.Node) bool) []string {
	seen := map[string]bool{}
	var sources []string
	root.Walk(func(item *htmlx.Node) bool {
		if item != root && skip != nil && skip(item) {
			return false
		}
		if item.Tag != "img" {
			return true
		}
		source := strings.TrimSpace(item.Attr("src"))
		if source == "" || strings.HasPrefix(source, "#") ||
			strings.HasPrefix(strings.ToLower(source), "javascript:") ||
			strings.EqualFold(source, "about:blank") {
			return true
		}
		if !seen[source] {
			seen[source] = true
			sources = append(sources, source)
		}
		return true
	})
	return sources
}

func parseCompositeQuestionSpecs(node *htmlx.Node, form *htmlx.Node, baseURL string, disabled map[*htmlx.Node]bool) ([]compositeQuestionSpec, bool, error) {
	container := node.FirstByClass("readComprehensionQues")
	parentCode := findCompositeTypeCode(node)
	if container == nil && parentCode == "" {
		return nil, false, nil
	}
	if container == nil {
		return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题缺少子题容器结构")
	}
	parentID, err := parseQuestionID(node)
	if err != nil {
		return nil, true, err
	}
	if containerID := strings.TrimSpace(container.Attr("data")); containerID != "" && containerID != parentID {
		return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题编号与容器不一致")
	}
	var fromInput string
	hasParentAnswerInput := false
	lowerParentAnswer := "answer" + strings.ToLower(parentID)
	checkParentInputs := func(scope *htmlx.Node) {
		if scope == nil {
			return
		}
		scope.Walk(func(item *htmlx.Node) bool {
			if item.Tag != "input" && item.Tag != "textarea" {
				return true
			}
			for _, value := range []string{item.Attr("id"), item.Attr("name")} {
				lower := strings.ToLower(strings.TrimSpace(value))
				if lower == "answertype"+strings.ToLower(parentID) && fromInput == "" {
					fromInput = strings.TrimSpace(item.Attr("value"))
				}
				if lower == lowerParentAnswer {
					hasParentAnswerInput = true
				}
			}
			return true
		})
	}
	checkParentInputs(node)
	if !hasParentAnswerInput || fromInput == "" {
		checkParentInputs(form)
	}
	if parentCode == "" {
		parentCode = fromInput
	}
	if parentCode == "" || (fromInput != "" && fromInput != parentCode) {
		return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题父题型与表单不一致")
	}
	if !hasParentAnswerInput {
		return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题缺少父级聚合提交字段")
	}

	parentTitleNode := node.First(func(item *htmlx.Node) bool {
		return item.HasClass("Zy_TItle") && !nodeIsDescendant(item, container)
	})
	parentTitle := ""
	if parentTitleNode != nil {
		parentTitle = htmlx.NodeText(parentTitleNode)
	}
	skipComposite := func(item *htmlx.Node) bool {
		return item == container || item.HasClass("readComprehensionQues")
	}
	var sharedImages []string
	var sharedAudios []WorkAudioRef
	if parentTitleNode != nil {
		sharedImages = collectNodeImageSources(parentTitleNode, skipComposite)
		sharedAudios, err = collectNodeAudioRefs(parentTitleNode, baseURL, skipComposite)
		if err != nil {
			return nil, true, err
		}
	} else {
		sharedImages = collectNodeImageSources(node, skipComposite)
		sharedAudios, err = collectNodeAudioRefs(node, baseURL, skipComposite)
		if err != nil {
			return nil, true, err
		}
	}

	var childNodes []*htmlx.Node
	container.Walk(func(item *htmlx.Node) bool {
		if item != container && item.HasClass("readCompreHensionItem") {
			childNodes = append(childNodes, item)
			return false
		}
		return true
	})
	if len(childNodes) == 0 {
		return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题未识别到可作答小题")
	}
	if len(childNodes) > maxWorkQuestions {
		return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题小题数量超出限制")
	}

	readingClass := "readingItem" + parentID
	specs := make([]compositeQuestionSpec, 0, len(childNodes))
	seenChild := map[string]bool{}
	for _, child := range childNodes {
		itemList := child.FirstByClass(readingClass)
		if itemList == nil {
			return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题小题缺少作答列表")
		}
		childID := strings.TrimSpace(itemList.Attr("itemid"))
		childCodeRaw := strings.TrimSpace(itemList.Attr("qtype"))
		qtid := strings.TrimSpace(itemList.Attr("data"))
		var hiddenChildID, hiddenChildType string
		child.Walk(func(item *htmlx.Node) bool {
			if item.Tag != "input" {
				return true
			}
			switch strings.ToLower(strings.TrimSpace(item.Attr("name"))) {
			case "readcomprehension-childid":
				hiddenChildID = strings.TrimSpace(item.Attr("value"))
			case "readcomprehension-childtype":
				hiddenChildType = strings.TrimSpace(item.Attr("value"))
			}
			return true
		})
		if childID == "" {
			childID = hiddenChildID
		} else if hiddenChildID != "" && hiddenChildID != childID {
			return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题小题编号不一致")
		}
		if childCodeRaw == "" {
			childCodeRaw = hiddenChildType
		} else if hiddenChildType != "" && hiddenChildType != childCodeRaw {
			return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题小题题型不一致")
		}
		if !safeWorkToken(childID) || seenChild[childID] {
			return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题小题编号无效或重复")
		}
		seenChild[childID] = true
		if qtid == "" {
			qtid = parentID + childID
		}
		if qtid != parentID+childID || !safeWorkToken(qtid) {
			return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题小题字段前缀异常")
		}
		childCodeInt, convErr := strconv.Atoi(childCodeRaw)
		if convErr != nil || childCodeInt < 0 || childCodeInt > 4 {
			return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题包含尚未支持的小题题型")
		}
		kind, err := workTypeFromCode(childCodeRaw)
		if err != nil {
			return nil, true, err
		}

		var childTitleBuilder strings.Builder
		var appendChildStem func(*htmlx.Node)
		appendChildStem = func(cur *htmlx.Node) {
			if cur == nil || cur == itemList || cur.Tag == "script" || cur.Tag == "style" || cur.Tag == "input" || cur.Tag == "textarea" {
				return
			}
			block := htmlx.IsBlockTag(cur.Tag)
			if block {
				childTitleBuilder.WriteByte(' ')
			}
			childTitleBuilder.WriteString(cur.Text)
			for _, sub := range cur.Children {
				appendChildStem(sub)
			}
			if block {
				childTitleBuilder.WriteByte(' ')
			}
		}
		appendChildStem(child)
		childStem := htmlx.CleanText(childTitleBuilder.String())
		fullTitle := childStem
		if parentTitle != "" && childStem != "" {
			fullTitle = parentTitle + "\n" + childStem
		} else if parentTitle != "" {
			fullTitle = parentTitle
		}
		if fullTitle == "" || len(fullTitle) > 16384 {
			return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合题题干为空或超出限制")
		}

		options, err := parseWorkOptions(child, qtid, kind.Kind)
		if err != nil {
			return nil, true, err
		}
		blanks, err := parseWorkBlanks(child, form, qtid, kind.Kind)
		if err != nil {
			return nil, true, err
		}
		if kind.Kind == "completion" {
			blankNumID := strings.ToLower("blankNum" + qtid)
			declaredBlankNum := 0
			child.Walk(func(item *htmlx.Node) bool {
				if item.Tag == "input" && strings.ToLower(strings.TrimSpace(item.Attr("id"))) == blankNumID {
					if parsed, parseErr := strconv.Atoi(strings.TrimSpace(item.Attr("value"))); parseErr == nil && parsed > 0 {
						declaredBlankNum = parsed
					}
					return false
				}
				return true
			})
			if declaredBlankNum > 0 && declaredBlankNum != blanks.Count {
				return nil, true, Fail(FailureCapabilityMissing, CodeParseUnrecognized, "复合填空小题空位数量不一致")
			}
		}
		answerField := ""
		if kind.Kind == "shortanswer" {
			field, fieldErr := parseWorkAnswerField(child, qtid, disabled)
			if fieldErr != nil {
				return nil, true, fieldErr
			}
			answerField = field
		}

		childImages := collectNodeImageSources(child, nil)
		mergedImages := make([]string, 0, len(sharedImages)+len(childImages))
		seenImg := map[string]bool{}
		for _, src := range append(append([]string(nil), sharedImages...), childImages...) {
			if !seenImg[src] {
				seenImg[src] = true
				mergedImages = append(mergedImages, src)
			}
		}

		childAudios, err := collectNodeAudioRefs(child, baseURL, nil)
		if err != nil {
			return nil, true, err
		}
		mergedAudios := make([]WorkAudioRef, 0, len(sharedAudios)+len(childAudios))
		seenAud := map[string]bool{}
		for _, ref := range append(append([]WorkAudioRef(nil), sharedAudios...), childAudios...) {
			key := ref.CacheKey()
			if !seenAud[key] {
				seenAud[key] = true
				mergedAudios = append(mergedAudios, ref)
			}
		}

		specs = append(specs, compositeQuestionSpec{
			ParentID:   parentID,
			ParentCode: parentCode,
			ChildID:    childID,
			ChildQTID:  qtid,
			ChildCode:  childCodeInt,
			Kind:       kind,
			Title:      fullTitle,
			Options:    options,
			Blanks:     blanks,
			AnswerName: answerField,
			ImageURLs:  mergedImages,
			AudioRefs:  mergedAudios,
		})
	}
	return specs, true, nil
}

func firstWorkValue(values url.Values, names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(values.Get(name)); value != "" {
			return value
		}
	}
	return ""
}
