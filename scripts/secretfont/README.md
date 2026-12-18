# 测验题面字形维护辅助工具（开发维护环境）

> **适用范围**：开发维护环境。正式导入 `github.com/onprs/ByebyeOCS-Chaoxing` 时已通过 `go:embed` 内置原版字体几何轮廓参考库（`internal/secretfont/secretfont_reference.bin.gz`），无需安装外部字体、Python 或浏览器。

## 维护环境依赖

- Go `1.26+`
- Python `3.12+`，在隔离虚拟环境中安装 `pillow` 与 `fonttools`
- 使用打标脚本（`label_pages.py` / `label_pages_parallel.py`）时需本机具备思源黑体 / Noto Sans CJK SC 字库文件（默认路径 `/usr/share/fonts/opentype/noto/NotoSansCJK-DemiLight.ttc`，可通过环境变量 `CHAOXING_SECRETFONT_REF` 与 `CHAOXING_SECRETFONT_REF_INDEX` 覆盖）

## Python 页面采样与离线打标（维护环境）

```bash
# 1. 创建隔离虚拟环境并安装依赖（Windows 可改用 .local\probe\venv\Scripts\pip）
python3 -m venv .local/probe/venv
.local/probe/venv/bin/pip install pillow fonttools

# 2. （可选）从本地维护数据库读取待采样测验章节并抓取页面样本到 .local/probe/pages/
#    需配置仓库根私密 .env（参考 .env.example）与本地研究工具 .local/chaoxing-progress-research/
.local/probe/venv/bin/python scripts/secretfont/fetch_pages.py

# 3. 对样本页面执行单进程或并行候选标签生成（结果输出至 .local/probe/secretfont-labels-v3.json）
.local/probe/venv/bin/python scripts/secretfont/label_pages.py .local/probe/pages/*.html
.local/probe/venv/bin/python scripts/secretfont/label_pages_parallel.py 6 .local/probe/pages/*.html
```

## Go 维护与诊断命令

```bash
# 1. 重建原版字体几何轮廓参考库（需下载对应 SHA-256 的 SourceHanSansSC-Normal.otf）
go run ./tools/secretfont-reference \
  -font .local/font-build/SourceHanSansSC-Normal.otf \
  -sha256 36eb5329cfd4850e8b514b6a2184da169f319fc349b60f23462ab23a5b622d14 \
  -out internal/secretfont/secretfont_reference.bin.gz

# 2. 从 TTF 源字体生成形状兜底特征表（FRB2）
go run ./tools/secretfont-features \
  -font .local/font-build/reference.ttf \
  -out internal/secretfont/secretfont_features.bin.gz

# 3. 对已保存的加密页面执行只读字形核查
go run ./tools/secretfont-audit -pages .local/probe/pages

# 4. 对比单页字形签名与索引覆盖情况
go run ./tools/check-signatures testdata/secretfont-page.html internal/secretfont/secretfont_index.txt

# 5. 结合人工核对表更新历史兼容签名索引
go run ./tools/secretfont-index \
  -manifest .local/probe/secretfont-labels-v3.json \
  -curated internal/secretfont/secretfont_curated.txt \
  -out internal/secretfont/secretfont_index.txt
```

原版字体几何轮廓参考库的原理、SHA-256 校验值与可复现重建步骤见 [docs/development/secretfont-index.md](../../docs/development/secretfont-index.md)。
