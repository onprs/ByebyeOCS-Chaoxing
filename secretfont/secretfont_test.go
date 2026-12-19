package secretfont_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/onprs/ByebyeOCS-Chaoxing/secretfont"
)

func TestDecodeHTMLAndReferenceLifecycle(t *testing.T) {
	pagePath := filepath.Join("..", "testdata", "secretfont-page.html")
	payload, err := os.ReadFile(pagePath)
	if err != nil {
		t.Fatal(err)
	}

	var ref *secretfont.Reference
	if !secretfont.HasEmbeddedReference() {
		refPath := filepath.Join("..", "internal", "secretfont", "secretfont_reference.bin.gz")
		ref, err = secretfont.LoadReferenceFile(refPath)
		if err != nil {
			t.Fatalf("外置加载参考库失败: %v", err)
		}
		if ref.EntryCount() < 40000 {
			t.Fatalf("参考库条目数异常: %d", ref.EntryCount())
		}
		secretfont.SetDefaultReference(ref)
		defer secretfont.ReleaseDefaultReference()
	}

	res, err := secretfont.DecodeHTML(payload, ref)
	if err != nil {
		t.Fatalf("离线 HTML 解码失败: %v", err)
	}
	if !res.HadFont || res.ResolvedCount == 0 {
		t.Fatalf("解码统计异常: %+v", res)
	}
	if !strings.Contains(res.VisibleText, "指的性目含") {
		t.Fatalf("可见文本未还原: %s", res.VisibleText)
	}
	if !strings.Contains(res.HTML, `aria-label="A 指的性目含"`) {
		t.Fatalf("HTML 属性未还原: %s", res.HTML)
	}

	secretfont.ReleaseDefaultReference()
	if secretfont.DefaultReferenceLoaded() {
		t.Fatal("释放后默认参考库仍处于加载状态")
	}

	// 纯明文 HTML 原样返回且不加载字体。
	plain, err := secretfont.DecodeHTML([]byte(`<html><body><p>普通题干</p></body></html>`), nil)
	if err != nil {
		t.Fatalf("明文 HTML 处理失败: %v", err)
	}
	if plain.HadFont || plain.VisibleText != "普通题干" {
		t.Fatalf("明文 HTML 结果错误: %+v", plain)
	}
}

func TestCurrentStatusConcurrentWithReleaseDoesNotReload(t *testing.T) {
	secretfont.ReleaseDefaultReference()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				st := secretfont.CurrentStatus()
				if st.DefaultLoaded {
					t.Errorf("释放后 CurrentStatus 不应触发重加载: %+v", st)
					return
				}
				secretfont.ReleaseDefaultReference()
			}
		}()
	}
	wg.Wait()
}

func TestExternalBuildMissingReferenceReturnsSentinel(t *testing.T) {
	if secretfont.HasEmbeddedReference() {
		t.Skip("仅在 -tags secretfont_external 模式下验证未加载参考库哨兵错误")
	}
	secretfont.ReleaseDefaultReference()
	if _, err := secretfont.DefaultReference(); !errors.Is(err, secretfont.ErrReferenceMissing) {
		t.Fatalf("外置模式未加载时 DefaultReference 应返回 ErrReferenceMissing: %v", err)
	}
}
