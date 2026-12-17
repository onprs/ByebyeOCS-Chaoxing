# 测验题面字形维护辅助工具（开发维护环境）

> **适用范围**：开发维护环境。正式使用 `github.com/onprs/ByebyeOCS-Chaoxing` 时已通过 `embed` 内置原版字体几何轮廓参考库（`secretfont_reference.bin.gz`），无需安装外部字体、Python 或浏览器。

## 维护环境依赖

- Go `1.26+`
- Python `3.12+`，在隔离虚拟环境中安装 `pillow` 与 `fonttools`
- 对照渲染时需本机具备思源黑体 / Noto Sans CJK SC 字库文件

## 常用维护命令

```bash
# 1. 重建原版字体几何轮廓参考库（需下载对应 SHA-256 的 SourceHanSansSC-Normal.otf）
go run ./tools/secretfont-reference \
  -font .local/font-build/SourceHanSansSC-Normal.otf \
  -sha256 36eb5329cfd4850e8b514b6a2184da169f319fc349b60f23462ab23a5b622d14 \
  -out secretfont_reference.bin.gz

# 2. 对已保存的加密页面执行只读字形核查
go run ./tools/secretfont-audit -pages .local/probe/pages

# 3. 结合人工核对表更新历史兼容签名索引
go run ./tools/secretfont-index \
  -manifest .local/probe/secretfont-labels-v3.json \
  -curated secretfont_curated.txt \
  -out secretfont_index.txt
```
