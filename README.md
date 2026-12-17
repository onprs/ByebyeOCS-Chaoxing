# ByebyeOCS-Chaoxing

纯 Go 实现的学习通（超星）原生 HTTP 协议库与任务点执行器，无浏览器或媒体解码器依赖。

## 功能概览

- **身份验证与主体探针**：支持账号登录（`Verifier`）与可信会话主体核验（`ProfileSubjectProbe`、`JSONSubjectProbe`），产出可序列化的 `Session`。
- **课程目录与任务点读取**：支持课程列表（`ListCourses`）、多级章节目录树（`DiscoverCourse` / `DiscoverCourseWithHint`）、课程/章节/测验关闭状态识别、卡片页码目录缓存（`SetResourceCache`）、无 Cookie 封面安全重编码（`FetchCourseCover`）以及单次操作隔离的 Cookie 作用域（`BeginSession` / `BeginWorkSession`）。
- **原生 HTTP 任务执行**：`HTTPExecutor` 支持普通视频、音频及文档/阅读任务点的受控原生 HTTP 推进与执行观察回传，并将请求观察与独立平台核验（`CheckTask` / `Verify`）严格分离。
- **章节测验与动态字形还原**：支持测验试卷读取（`ReadWork`）、受限题目图片/音频拉取、动态混淆字体几何轮廓还原（内置原版参考库，无需外部字体或 OCR）、确定性答案映射（`MapWorkAnswer`）以及防重放指纹核对提交（`SubmitWork`）。
- **默认安全约束**：平台读取、登录与执行默认关闭；强制域名白名单、HTTPS/TLS、公网 IP 校验、重定向与响应体上限、自适应请求节流以及验证码/身份失效/403/429 分类中止。

## 系统要求

- Go `1.26+`

## 安装

```bash
go get github.com/onprs/ByebyeOCS-Chaoxing
```

## 基本用法

```go
package main

import (
	"context"
	"time"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
)

func example(ctx context.Context, sessionBytes []byte) error {
	platform, err := chaoxing.NewPlatform(chaoxing.Options{
		ReadOnlyEnabled:     true,
		RequestInterval:     300 * time.Millisecond,
		DiscoverConcurrency: 4,
	})
	if err != nil {
		return err
	}

	courses, err := platform.ListCourses(ctx, sessionBytes)
	if err != nil {
		return err
	}
	_ = courses

	executor, err := chaoxing.NewHTTPExecutor(chaoxing.HTTPExecutorOptions{
		Enabled:         true,
		Authorized:      true,
		Concurrency:     4,
		RequestInterval: 300 * time.Millisecond,
	})
	if err != nil {
		return err
	}
	_ = executor
	return nil
}
```

### 核心入口

- `NewVerifier` + `NewProfileSubjectProbe` / `NewJSONSubjectProbe`：登录并核验学习通主体，返回序列化会话字节流。
- `NewPlatform`：提供 `ListCourses`、`DiscoverCourse`、`DiscoverCourseWithHint`、`CheckTask`、`Verify`、`FetchCourseCover`、`ReadWork` 与 `SubmitWork`。
- `NewHTTPExecutor`：提供视频、音频与文档/阅读任务点的原生 HTTP 执行。
- `MapWorkAnswer`：将单选、多选、判断、填空、简答五类题型的答案映射为当前试卷的原始提交值。
- `github.com/onprs/ByebyeOCS-Chaoxing/chaoxingtest`：面向集成测试的隔离构造辅助，可接入 `httptest.NewTLSServer`。

## 维护工具（仅限仓库维护环境）

常规作为 Go 模块导入时无需以下工具。需要重建内置字形参考库或审计离线测验页面样本时，请参阅 [docs/development/secretfont-index.md](docs/development/secretfont-index.md) 与 [scripts/secretfont/README.md](scripts/secretfont/README.md)。

## 许可证

本项目代码采用 [MIT License](LICENSE)。内置字形参考库涉及的第三方字体与 Unicode 数据许可声明见 [NOTICE](NOTICE) 与 `licenses/` 目录。
