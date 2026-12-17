package chaoxing

import (
	"errors"
	"reflect"
	"testing"
)

func TestMapWorkAnswersUsePlatformValues(t *testing.T) {
	options := []WorkOption{{Label: "A", Value: "option-11", Text: "第一项"},
		{Label: "B", Value: "option-22", Text: "第二项"}, {Label: "C", Value: "option-33", Text: "第三项"}}
	cases := []struct {
		name, kind, raw string
		blanks          int
		options         []WorkOption
		want            []string
	}{
		{"单选标签", "single", "B", 0, options, []string{"option-22"}},
		{"完整选项", "single", "第二项", 0, options, []string{"option-22"}},
		{"标准前缀", "single", "答案：b", 0, options, []string{"option-22"}},
		{"多选按平台排序", "multiple", "C#A", 0, options, []string{"option-11", "option-33"}},
		{"紧凑多选", "multiple", "CA", 0, options, []string{"option-11", "option-33"}},
		{"多选去重", "multiple", "C#A#C", 0, options, []string{"option-11", "option-33"}},
		{"判断标准值", "judgement", "对", 0, nil, []string{"true"}},
		{"判断反向选项", "judgement", "错误", 0, []WorkOption{{Label: "A", Value: "a", Text: "错误"}, {Label: "B", Value: "b", Text: "正确"}}, []string{"a"}},
		{"判断标签", "judgement", "B", 0, []WorkOption{{Label: "A", Value: "true", Text: "正确"}, {Label: "B", Value: "false", Text: "错误"}}, []string{"false"}},
		{"填空顺序", "completion", "甲#乙", 2, nil, []string{"甲", "乙"}},
		{"单空保留字符", "completion", "C#", 1, nil, []string{"C#"}},
		{"简答保留完整内容", "shortanswer", "A 与 B 的关系如下：\n第一行。", 0, nil, []string{"A 与 B 的关系如下：\n第一行。"}},
		{"单选带标签与文本", "single", "C. 第三项", 0, options, []string{"option-33"}},
		{"单选带全角括号指数", "single", "A（2^n）", 0, []WorkOption{{Label: "A", Value: "A", Text: "2n"}, {Label: "B", Value: "B", Text: "B"}, {Label: "C", Value: "C", Text: "n"}, {Label: "D", Value: "D", Text: "D"}}, []string{"A"}},
		{"多空分号与括号说明", "completion", "交流电压；直流电压；直流电流（毫安）；电阻", 4, nil, []string{"交流电压", "直流电压", "直流电流（毫安）", "电阻"}},
		{"多空顿号分隔", "completion", "基极、发射极、集电极", 3, nil, []string{"基极", "发射极", "集电极"}},
		{"多空逗号分隔", "completion", "TTL，CMOS", 2, nil, []string{"TTL", "CMOS"}},
		{"双空连词分隔", "completion", "铁芯和绕组", 2, nil, []string{"铁芯", "绕组"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MapWorkAnswer(WorkQuestion{ID: "question-1", Type: tc.kind, Options: tc.options, Blanks: tc.blanks}, tc.raw)
			if err != nil || got.QuestionID != "question-1" || !reflect.DeepEqual(got.Values, tc.want) {
				t.Fatalf("答案映射不正确: %+v, %v", got, err)
			}
		})
	}
}

func TestMapWorkAnswersRejectAmbiguityAndMissingAnswers(t *testing.T) {
	options := []WorkOption{{Label: "A", Value: "1", Text: "相同文本"}, {Label: "B", Value: "2", Text: "相同文本"}}
	cases := []struct {
		name, kind, answer string
		blanks             int
	}{
		{"空答案", "single", "", 0},
		{"模糊文本", "single", "相同", 0},
		{"重复选项文本", "single", "相同文本", 0},
		{"单选多个标签", "single", "A#B", 0},
		{"多选部分无效", "multiple", "A#D", 0},
		{"含糊判断", "judgement", "大概正确", 0},
		{"填空缺项", "completion", "甲", 2},
		{"填空空值", "completion", "甲#", 2},
		{"未知空数", "completion", "甲", 0},
		{"未知题型", "matching", "A", 0},
		{"控制字符", "shortanswer", "正文\x00后续", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := MapWorkAnswer(WorkQuestion{ID: "question-1", Type: tc.kind, Options: options, Blanks: tc.blanks}, tc.answer)
			var failure *Failure
			if !errors.As(err, &failure) {
				t.Fatalf("错误答案没有分类停止: %v", err)
			}
		})
	}
}

func TestMapWorkAnswersStripCompletionStemPrefixes(t *testing.T) {
	cases := []struct {
		name   string
		title  string
		blanks int
		raw    string
		want   []string
	}{
		{
			name:   "剥离不靠近不接触前缀",
			title:  "34 【填空题】 安全用电的原则是：不靠近 ，不接触 。",
			blanks: 2,
			raw:    "不靠近高压带电体，不接触低压带电体",
			want:   []string{"高压带电体", "低压带电体"},
		},
		{
			name:   "剥离图形编号前缀与句末句号",
			title:  "1 【填空题】 用示波器观察NPN管共射单级放大器输出电压得到下图所示三种削波失真的波形，请分别写出失真的类型，其中图（a）为 ，图（b）为 ，图（c）为 。 （5.0分）",
			blanks: 3,
			raw:    "图（a）为截止失真；图（b）为饱和失真；图（c）为双向失真（饱和与截止失真同时出现）。",
			want:   []string{"截止失真", "饱和失真", "双向失真（饱和与截止失真同时出现）"},
		},
		{
			name:   "剥离等式前缀",
			title:  "1 【填空题】 写出以下逻辑图的表达式，（a）Y= ，（b）Y= 。",
			blanks: 2,
			raw:    `（a）Y=\overline{A+B+1}=0；（b）Y=\overline{A\cdot B\cdot 0}=1`,
			want:   []string{`\overline{A+B+1}=0`, `\overline{A\cdot B\cdot 0}=1`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MapWorkAnswer(WorkQuestion{
				ID:     "q-stem",
				Type:   "completion",
				Title:  tc.title,
				Blanks: tc.blanks,
			}, tc.raw)
			if err != nil || !reflect.DeepEqual(got.Values, tc.want) {
				t.Fatalf("题干前缀剥离结果异常: got=%+v err=%v want=%v", got, err, tc.want)
			}
		})
	}
}
