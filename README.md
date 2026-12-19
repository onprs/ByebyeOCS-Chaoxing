# ByebyeOCS-Chaoxing

纯 Go 实现的学习通（超星）原生 HTTP 协议库、纯离线协议原语集与跨语言桥接内核，无浏览器或媒体解码器依赖。支持作为 Go 模块直接集成，或通过 Android/iOS 原生库、C-ABI 动态库与独立 CLI/Sidecar 接入任意编程体系。

## 功能概览

- **身份验证与主体核验**：`Client.Login`、`ProbeSubject`（支持账户资料页与 JSON 端点）与 `LoginAndVerify`，产出可序列化的 `Session`。
- **课程目录与任务点读取**：`ListCourses`、`DiscoverCourse`、`DiscoverCourseWithHint`（支持由 `CourseSnapshot.StructureHint()` 导出结构指纹）、`CheckTask`、`FetchCourseCover`、可导入/导出的章节卡片目录缓存（`SetResourceCache`、`ExportResourceCache`、`ImportResourceCache`）以及显式隔离的会话作用域（`NewSessionScope`）。
- **音视频与文档任务执行**：支持托管式执行（`RunMedia`、`ExecuteDocument`）与可序列化断点推进（`PrepareMedia`、`StepMedia`），并将执行观察与独立平台核验（`CheckTask`）分离。
- **章节测验与动态字形还原**：支持测验读取（`ReadWork`）、确定性答案映射（`MapWorkAnswer`）、两阶段提交（`PrepareWorkSubmission` / `CommitWorkSubmission`）与一键核对提交（`SubmitWork`）；内置动态混淆字体轮廓还原，支持外置参考库与按需释放内存。
- **纯离线原语与多生态跨语言接入**：根包与 `protocol` 提供零网络 I/O 的加密、签名、页面解析与答案映射；`bridge`、`mobile`、`cabi` 与 `cmd/chaoxing-bridge` 共享同一份版本化 JSON 契约 [schema/bridge-v1.schema.json](schema/bridge-v1.schema.json)（含全部 37 个同步方法与后台任务的入参/出参定义），HTTP/SSE Sidecar 同时提供 [schema/openapi-v1.yaml](schema/openapi-v1.yaml)。
- **默认安全约束与网络扩展**：登录、读取、执行与测验提交能力默认关闭；支持域名白名单、HTTPS/TLS、公网 IP 校验、响应体与重定向限制、自适应节流（支持 `UpdatePacing` 动态调整），并支持按需配置代理、自定义根证书、DNS 与外部 `HTTPTransport`。

## 系统要求

- Go `1.26+`
- 构建 C-ABI 动态库时需 C 编译器（Linux/macOS 使用 `gcc`/`clang`，Windows 使用 MinGW-w64）
- 构建 Android AAR / iOS XCFramework 时需 `gomobile` 及对应移动平台工具链（Android 15+ 16KB 页对齐需 NDK r28+）

## 安装与使用

### 1. Go 原生模块

```bash
go get github.com/onprs/ByebyeOCS-Chaoxing
```

```go
package main

import (
	"context"

	chaoxing "github.com/onprs/ByebyeOCS-Chaoxing"
)

func example(ctx context.Context, session chaoxing.Session) error {
	client, err := chaoxing.NewClient(chaoxing.ClientOptions{
		Capabilities: chaoxing.CapabilitiesConfig{
			AllowRead:    true,
			AllowExecute: true,
		},
		Pacing: chaoxing.PacingConfig{
			ChapterConcurrency: 12,
			RequestIntervalMs:  40,
			RequestBurst:       4,
		},
	})
	if err != nil {
		return err
	}
	defer client.Close()

	listRes, err := client.ListCourses(ctx, session)
	if err != nil {
		return err
	}
	_ = listRes.Courses
	return nil
}
```

对包体或内存占用敏感的场景（如移动端）可使用外置字形参考库模式构建，并在运行期按需通过 `secretfont.LoadReferenceFile` / `secretfont.LoadReference` 加载、通过 `secretfont.ReleaseDefaultReference` 释放：

```bash
go build -tags secretfont_external ./...
```

### 2. Android / iOS 原生库（`mobile/`）

先克隆仓库并在仓库根目录执行构建命令：

```bash
git clone https://github.com/onprs/ByebyeOCS-Chaoxing.git
cd ByebyeOCS-Chaoxing
```

- **Android AAR**（支持通过 `Hooks.Transport` 注入 OkHttp，并通过 `ReleaseDefaultSecretFontReference()` 响应内存回收）：

```bash
./scripts/build/android.sh
```

脚本默认附加 `-tags secretfont_external` 与 Android 15+ 16KB 页对齐标志，在输出目录生成 `chaoxing.aar` 及跨 ABI 共享的 `secretfont_reference.bin.gz` 资产文件。

- **iOS XCFramework**（需在 macOS 安装 Xcode 与 `gomobile` 后执行）：

```bash
./scripts/build/ios.sh
```

脚本默认附加 `-tags secretfont_external`，在输出目录生成 `Chaoxing.xcframework` 及独立 `secretfont_reference.bin.gz` 资产文件。

### 3. C-ABI 共享库（`cabi/` — Flutter / Python / Node.js / Rust / C# / C++）

先克隆仓库并进入仓库根目录，随后按操作系统执行对应构建脚本：

Linux / macOS：

```bash
./scripts/build/cabi.sh
# 外置参考库模式：
SECRETFONT_EXTERNAL=1 ./scripts/build/cabi.sh
```

Windows (PowerShell)：

```powershell
.\scripts\build\cabi.ps1
# 外置参考库模式：
.\scripts\build\cabi.ps1 -ExternalSecretFont
```

产物包含动态库（`libchaoxing.so` / `libchaoxing.dylib` / `chaoxing.dll`）与自动生成的 C 头文件，支持 `chaoxing_create_engine_ex` 注入宿主网络传输、持久化缓存与事件回调，并提供 `chaoxing_load_secretfont_ref_file` / `chaoxing_load_secretfont_ref_bytes` / `chaoxing_release_secretfont_ref` / `chaoxing_secretfont_status` 进程级参考库控制；所有返回字符串由调用方通过 `chaoxing_free_string` 释放。

### 4. 单二进制子进程与 Sidecar（`cmd/chaoxing-bridge`）

```bash
go install github.com/onprs/ByebyeOCS-Chaoxing/cmd/chaoxing-bridge@latest
```

- **stdio JSON-RPC 2.0 子进程模式**（适合 Python / Node.js / Electron / Tauri）：
  ```bash
  chaoxing-bridge stdio --config-json '{"capabilities":{"allow_read":true}}'
  ```
- **本地 HTTP / Unix Socket + SSE Sidecar 模式**（默认仅监听 `127.0.0.1:18765`，监听非回环地址时必须设置 `--token` 或 `CHAOXING_BRIDGE_TOKEN`，完整 OpenAPI 契约见 [schema/openapi-v1.yaml](schema/openapi-v1.yaml)）：
  ```bash
  chaoxing-bridge serve --listen 127.0.0.1:18765 --config-json '{"capabilities":{"allow_read":true}}'
  ```
  主要端点：`GET /healthz`、`GET /v1/meta`、`POST /v1/engines`、`DELETE /v1/engines/{handle}`、`POST /v1/invoke`、`POST /v1/cancel`、`POST /v1/jobs`、`GET /v1/jobs/{jobID}/events` 与 `GET /v1/jobs/{jobID}/stream`（SSE）。
- **Docker Sidecar 容器**（需克隆仓库后构建）：
  ```bash
  docker build -t chaoxing-bridge .
  docker run -p 18765:18765 -e CHAOXING_BRIDGE_TOKEN=your-secret-token chaoxing-bridge
  ```

## 公开包与入口一览

- `github.com/onprs/ByebyeOCS-Chaoxing`：统一客户端 `Client`、显式会话作用域 `SessionScope`、分步与托管执行 API 及网络传输适配（`NewNetHTTPTransport`）。
- `github.com/onprs/ByebyeOCS-Chaoxing/protocol`：跨语言数据模型、统一错误码（`Error`）及纯离线登录加密、进度签名、目录/卡片/测验解析与答案映射。
- `github.com/onprs/ByebyeOCS-Chaoxing/secretfont`：独立的动态混淆字体解码器与参考库按需加载/释放控制。
- `github.com/onprs/ByebyeOCS-Chaoxing/bridge`：跨语言 JSON 命令分发引擎 `Engine`、整数句柄注册表 `Registry`、后台托管任务事件流及宿主传输/缓存/事件回调接口。
- `github.com/onprs/ByebyeOCS-Chaoxing/mobile`：面向 `gomobile bind` 的 Android / iOS 原生绑定层。
- `github.com/onprs/ByebyeOCS-Chaoxing/cabi`：C-ABI 共享库导出入口（`-buildmode=c-shared`）。
- `github.com/onprs/ByebyeOCS-Chaoxing/cmd/chaoxing-bridge`：`stdio` JSON-RPC 2.0 与本地 HTTP/UDS + SSE Sidecar 独立程序。
- `github.com/onprs/ByebyeOCS-Chaoxing/chaoxingtest`：集成测试构造辅助，可快速接入 `httptest.NewTLSServer`。

## 维护工具（仅限仓库维护环境）

常规作为 Go 模块或跨语言产物使用时无需以下工具。需要重建内置字形参考库或审计离线测验页面样本时，请参阅 [docs/development/secretfont-index.md](docs/development/secretfont-index.md) 与 [scripts/secretfont/README.md](scripts/secretfont/README.md)。

## 许可证

本项目代码采用 [MIT License](LICENSE)。内置字形参考库涉及的第三方字体与 Unicode 数据许可声明见 [NOTICE](NOTICE) 与 `licenses/` 目录。
