package mobile_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
	"github.com/onprs/ByebyeOCS-Chaoxing/bridge"
	"github.com/onprs/ByebyeOCS-Chaoxing/mobile"
	"github.com/onprs/ByebyeOCS-Chaoxing/protocol"
)

func validateGomobileAST(fset *token.FileSet, files []*ast.File) []string {
	var violations []string
	addErr := func(pos token.Pos, format string, args ...any) {
		violations = append(violations, fmt.Sprintf("%s: %s", fset.Position(pos), fmt.Sprintf(format, args...)))
	}

	localStructs := map[string]bool{}
	localInterfaces := map[string]bool{}
	for _, file := range files {
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts := spec.(*ast.TypeSpec)
				if !ts.Name.IsExported() {
					continue
				}
				if ts.Assign.IsValid() {
					addErr(ts.Pos(), "导出类型别名 %s 不被 gomobile 支持", ts.Name.Name)
					continue
				}
				if ts.TypeParams != nil && len(ts.TypeParams.List) > 0 {
					addErr(ts.Pos(), "导出泛型类型 %s 不被 gomobile 支持", ts.Name.Name)
				}
				switch ts.Type.(type) {
				case *ast.StructType:
					localStructs[ts.Name.Name] = true
				case *ast.InterfaceType:
					localInterfaces[ts.Name.Name] = true
				}
			}
		}
	}

	allowedBasic := map[string]bool{
		"bool": true, "int": true, "int8": true, "int16": true, "int32": true, "int64": true,
		"float32": true, "float64": true, "string": true, "error": true,
	}

	var checkType func(expr ast.Expr, pos token.Pos, allowError bool)
	checkType = func(expr ast.Expr, pos token.Pos, allowError bool) {
		switch typ := expr.(type) {
		case *ast.Ident:
			if typ.Name == "error" {
				if !allowError {
					addErr(pos, "error 不应出现在该位置")
				}
				return
			}
			if allowedBasic[typ.Name] || localInterfaces[typ.Name] {
				return
			}
			if localStructs[typ.Name] {
				addErr(pos, "gomobile 禁止按值传递结构体 %q，请使用指针 *%s", typ.Name, typ.Name)
				return
			}
			addErr(pos, "不支持 gomobile 导出的标识符类型 %q", typ.Name)
		case *ast.StarExpr:
			id, ok := typ.X.(*ast.Ident)
			if !ok || !localStructs[id.Name] {
				addErr(pos, "gomobile 仅允许指向本包导出结构体的指针类型")
			}
		case *ast.ArrayType:
			id, ok := typ.Elt.(*ast.Ident)
			if typ.Len != nil || !ok || id.Name != "byte" {
				addErr(pos, "gomobile 仅允许 []byte 切片，禁止其他数组/切片类型")
			}
		default:
			addErr(pos, "不支持 gomobile 导出的复合类型 %T（禁止 map/func/chan/外部包类型）", expr)
		}
	}

	checkFuncType := func(name string, ft *ast.FuncType, pos token.Pos) {
		if ft.TypeParams != nil && len(ft.TypeParams.List) > 0 {
			addErr(pos, "导出函数/方法 %s 禁止使用泛型类型参数", name)
		}
		if ft.Params != nil {
			for _, field := range ft.Params.List {
				checkType(field.Type, pos, false)
			}
		}
		if ft.Results != nil {
			total := 0
			var resultExprs []ast.Expr
			for _, field := range ft.Results.List {
				n := len(field.Names)
				if n == 0 {
					n = 1
				}
				for range n {
					total++
					resultExprs = append(resultExprs, field.Type)
				}
			}
			if total > 2 {
				addErr(pos, "导出函数/方法 %s 返回值超过 2 个", name)
				return
			}
			for i, r := range resultExprs {
				allowErr := (total == 1 && i == 0) || (total == 2 && i == 1)
				if total == 2 && i == 1 {
					id, ok := r.(*ast.Ident)
					if !ok || id.Name != "error" {
						addErr(pos, "导出函数/方法 %s 的第 2 个返回值必须为 error", name)
						continue
					}
				}
				checkType(r, pos, allowErr)
			}
		}
	}

	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if !d.Name.IsExported() {
					continue
				}
				if d.Recv != nil && len(d.Recv.List) > 0 {
					recvType := d.Recv.List[0].Type
					if star, ok := recvType.(*ast.StarExpr); ok {
						recvType = star.X
					}
					if id, ok := recvType.(*ast.Ident); !ok || !id.IsExported() {
						continue
					}
				}
				checkFuncType(d.Name.Name, d.Type, d.Pos())
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts := spec.(*ast.TypeSpec)
					if !ts.Name.IsExported() || ts.Assign.IsValid() {
						continue
					}
					switch st := ts.Type.(type) {
					case *ast.StructType:
						for _, field := range st.Fields.List {
							if len(field.Names) == 0 {
								addErr(field.Pos(), "导出结构体 %s 禁止匿名嵌入字段", ts.Name.Name)
								continue
							}
							for _, fname := range field.Names {
								if fname.IsExported() {
									checkType(field.Type, field.Pos(), false)
								}
							}
						}
					case *ast.InterfaceType:
						for _, method := range st.Methods.List {
							if len(method.Names) == 0 {
								addErr(method.Pos(), "导出接口 %s 禁止嵌入接口或类型约束", ts.Name.Name)
								continue
							}
							ft, ok := method.Type.(*ast.FuncType)
							if !ok {
								addErr(method.Pos(), "接口 %s 包含非方法成员", ts.Name.Name)
								continue
							}
							for _, mname := range method.Names {
								if !mname.IsExported() {
									addErr(method.Pos(), "导出接口 %s 禁止包含非导出方法 %s", ts.Name.Name, mname.Name)
									continue
								}
								checkFuncType(ts.Name.Name+"."+mname.Name, ft, method.Pos())
							}
						}
					default:
						addErr(ts.Pos(), "导出类型 %s 不支持作为 gomobile 顶层定义", ts.Name.Name)
					}
				}
			}
		}
	}
	return violations
}

// TestMobileExportedAPIConformsToGomobileBindRules 通过 AST 静态扫描确保 mobile 包全部非测试源码的导出签名
// 严格遵守 gomobile bind 类型子集，防止后续改动引入不兼容的外部类型、值传递结构体、指针接口、泛型或非 byte 切片。
func TestMobileExportedAPIConformsToGomobileBindRules(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读取 mobile 目录失败: %v", err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatalf("解析 %s 失败: %v", entry.Name(), err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatal("未找到任何 mobile 包源码文件")
	}
	for _, msg := range validateGomobileAST(fset, files) {
		t.Error(msg)
	}
}

func TestMobileASTGateRejectsIllegalGomobileSignatures(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "指针指向接口",
			src:  "package mobile\ntype I interface { F() }\nfunc Bad(x *I) {}",
			want: "仅允许指向本包导出结构体的指针类型",
		},
		{
			name: "按值传递结构体",
			src:  "package mobile\ntype S struct { A int }\nfunc Bad(x S) {}",
			want: "禁止按值传递结构体",
		},
		{
			name: "结构体匿名嵌入字段",
			src:  "package mobile\ntype Base struct{}\ntype Child struct { Base }",
			want: "禁止匿名嵌入字段",
		},
		{
			name: "导出接口含非导出方法",
			src:  "package mobile\ntype I interface { hidden() }",
			want: "禁止包含非导出方法",
		},
		{
			name: "导出类型别名",
			src:  "package mobile\ntype Alias = string",
			want: "导出类型别名",
		},
		{
			name: "导出泛型类型与函数",
			src:  "package mobile\ntype Box[T any] struct { V int }\nfunc Identity[T any](x int) int { return x }",
			want: "泛型",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "sample.go", tc.src, 0)
			if err != nil {
				t.Fatalf("解析测试样本失败: %v", err)
			}
			got := validateGomobileAST(fset, []*ast.File{f})
			if len(got) == 0 {
				t.Fatalf("预期拦截非法签名 %s，但未报告任何违规", tc.name)
			}
			joined := strings.Join(got, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("违规信息未包含预期提示 %q:\n%s", tc.want, joined)
			}
		})
	}
}

type mockMobileTransport struct {
	client *http.Client
}

func (m mockMobileTransport) DoJSON(reqJSON []byte) ([]byte, error) {
	var req protocol.HTTPRequest
	if err := json.Unmarshal(reqJSON, &req); err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequest(req.Method, req.URL, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	for k, vals := range req.Headers {
		for _, v := range vals {
			httpReq.Header.Add(k, v)
		}
	}
	resp, err := m.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return json.Marshal(protocol.HTTPResponse{
		StatusCode: resp.StatusCode,
		FinalURL:   resp.Request.URL.String(),
		Headers:    resp.Header.Clone(),
		Body:       body,
	})
}

type mockMobileSink struct {
	mu     sync.Mutex
	events []bridge.JobEvent
}

func (s *mockMobileSink) OnEvent(eventJSON []byte) {
	var ev bridge.JobEvent
	if json.Unmarshal(eventJSON, &ev) == nil {
		s.mu.Lock()
		s.events = append(s.events, ev)
		s.mu.Unlock()
	}
}

func TestMobileEngineLifecycleHostHooksAndSecretFont(t *testing.T) {
	if mobile.SchemaVersion() != "v1" {
		t.Fatalf("SchemaVersion 异常: %s", mobile.SchemaVersion())
	}
	if !strings.Contains(mobile.SupportedMethodsJSON(), "media.prepare") {
		t.Fatalf("SupportedMethodsJSON 缺少核心方法: %s", mobile.SupportedMethodsJSON())
	}

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/courses":
			io.WriteString(w, `<li class="course"><a href="/visit/stucoursemiddle?courseid=1&clazzid=2&cpi=3">进入</a><span class="course-name" title="移动测试课"></span></li>`)
		case "/catalog":
			io.WriteString(w, `<div class="chapter_item" onclick="toOld('1','10','2')"><span class="catalog_name">第1章</span></div>`)
		case "/cards":
			io.WriteString(w, `<script>mArg={"attachments":[{"type":"video","jobid":"j1","objectId":"o1","isPassed":false}]};</script>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)

	cfg, _ := json.Marshal(chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{AllowRead: true},
		Network:      chaoxing.NetworkOptions{AllowedHosts: []string{u.Hostname()}, AllowPrivateNetworks: true},
		Pacing:       chaoxing.PacingConfig{RequestIntervalMs: 50},
		Endpoints: chaoxing.Endpoints{
			CourseList: server.URL + "/courses",
			Catalog:    server.URL + "/catalog",
			Cards:      server.URL + "/cards",
		},
	})

	sink := &mockMobileSink{}
	httpClient := &http.Client{
		Transport: server.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	eng, err := mobile.NewEngine(string(cfg), &mobile.Hooks{
		Transport: mockMobileTransport{client: httpClient},
		EventSink: sink,
	})
	if err != nil {
		t.Fatalf("mobile.NewEngine 失败: %v", err)
	}
	defer eng.Close()

	sess := chaoxing.Session{
		Cookies:    []chaoxing.Cookie{{Name: "UID", Value: "1001", Domain: u.Hostname(), Path: "/"}},
		UserAgent:  chaoxing.DefaultUserAgent,
		Authorized: true,
	}
	params, _ := json.Marshal(map[string]any{"session": sess})
	listRes, protoErr := bridge.UnmarshalEnvelope[chaoxing.CourseListResult]([]byte(eng.Invoke("mob-1", "course.list", string(params))))
	if protoErr != nil || len(listRes.Courses) != 1 || listRes.Courses[0].Title != "移动测试课" {
		t.Fatalf("mobile Invoke(course.list) 失败: %+v / %v", listRes, protoErr)
	}

	// 启动后台托管任务并同时验证 PollEvents 与 EventSink。
	jobParams, _ := json.Marshal(map[string]any{
		"session": sess,
		"course":  chaoxing.CourseRef{CourseID: "1", ClassID: "2", CPI: "3"},
	})
	started, protoErr := bridge.UnmarshalEnvelope[bridge.JobStartResult]([]byte(eng.StartJob("job.course.discover", string(jobParams))))
	if protoErr != nil || started.JobID == "" {
		t.Fatalf("mobile StartJob 失败: %+v / %v", started, protoErr)
	}
	var seq int64
	done := false
	for range 10 {
		poll, pErr := bridge.UnmarshalEnvelope[bridge.JobPollResult]([]byte(eng.PollEvents(started.JobID, seq, 2000)))
		if pErr != nil {
			t.Fatalf("mobile PollEvents 失败: %v", pErr)
		}
		seq = poll.LastSeq
		if poll.Done && poll.Status == "completed" {
			done = true
			break
		}
	}
	if !done {
		t.Fatal("mobile StartJob 未完成")
	}

	// 验证移动端全局参考库加载与 onTrimMemory 释放辅助。
	refPath := filepath.Join("..", "internal", "secretfont", "secretfont_reference.bin.gz")
	if err := mobile.LoadDefaultSecretFontReferenceFile(refPath); err != nil {
		t.Fatalf("LoadDefaultSecretFontReferenceFile 失败: %v", err)
	}
	if !strings.Contains(mobile.SecretFontStatusJSON(), `"default_loaded":true`) {
		t.Fatalf("加载后状态异常: %s", mobile.SecretFontStatusJSON())
	}
	mobile.ReleaseDefaultSecretFontReference()
	if !strings.Contains(mobile.SecretFontStatusJSON(), `"default_loaded":false`) {
		t.Fatalf("释放后状态异常: %s", mobile.SecretFontStatusJSON())
	}

	// 验证字节加载接口（模拟 Android AssetManager）。
	refBytes, err := os.ReadFile(refPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := mobile.LoadDefaultSecretFontReferenceBytes(refBytes); err != nil {
		t.Fatalf("LoadDefaultSecretFontReferenceBytes 失败: %v", err)
	}
	mobile.ReleaseDefaultSecretFontReference()
}
