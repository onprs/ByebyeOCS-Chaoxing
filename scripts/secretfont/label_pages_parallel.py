#!/usr/bin/env python3
"""并行 v3 打标。"""
import json, sys
from multiprocessing import Pool
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import label_pages as base


def work(path):
    try:
        return base.label_page(path)
    except Exception as error:
        return {"html": str(path), "error": str(error), "labels": {}}


def main():
    if len(sys.argv) < 3:
        print("用法: label_pages_parallel.py <进程数> <页面.html...>", file=sys.stderr)
        sys.exit(2)
    workers = int(sys.argv[1])
    if workers < 1:
        print("进程数必须大于等于 1", file=sys.stderr)
        sys.exit(2)
    paths = sys.argv[2:]
    results = []
    with Pool(workers) as pool:
        for index, item in enumerate(pool.imap_unordered(work, paths, chunksize=1), 1):
            if item:
                results.append(item)
            if index % 20 == 0:
                print(f"已处理 {index}/{len(paths)}", flush=True)
    base.PROBE.mkdir(parents=True, exist_ok=True)
    out = base.PROBE / "secretfont-labels-v3.json"
    out.write_text(json.dumps(results, ensure_ascii=False), encoding="utf-8")
    print("已写入", out, "页面", len(results))


if __name__ == "__main__":
    main()
