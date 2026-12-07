#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""把技能目录打成一个可搬迁的归档文件（Pack 侧）。

为什么是「一个文件」而不是复制目录：技能经常要送到**无法直连**的主机上
（不同网络、没有共享目录、只有一次复制粘贴或一次 `remote push` 的机会）。
一个自包含文件是唯一能过所有通道的形态；包内还带 MANIFEST，接收方可以据此
证明「路上没有丢件、没有截断」。

用法：
    py pack-skill.py                      # 默认打包 skills/remote
    py pack-skill.py skills/remote        # 指定技能目录（可多个 = 批量）
    py pack-skill.py --out dist skills/remote
    py pack-skill.py --list               # 只看会打进去哪些文件

产出的归档根目录结构：
    <技能名>/SKILL.md
    <技能名>/references/*.md
    <技能名>/bin/*.exe
    MANIFEST.json         # 版本、生成时间、逐文件 sha256 + 字节数

编码：文件名一律以 UTF-8 写入 zip（zipfile 默认带 UTF-8 标志位），
中文名在 Windows 资源管理器、7-Zip、macOS、Linux unzip 下都不会乱码。
"""

import argparse
import hashlib
import json
import os
import sys
import zipfile
from datetime import datetime

# 绝不入包的东西：版本库、编辑器/系统垃圾、Python 缓存、归档产物自身。
SKIP_DIRS = {".git", ".svn", "__pycache__", "node_modules", "dist", ".idea", ".vscode"}
SKIP_FILES = {".DS_Store", "Thumbs.db", "desktop.ini"}

ARCHIVE_VERSION = 1


def sha256_of(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def collect(skill_dir):
    """列出技能目录下所有该入包的文件（相对路径按 / 归一，便于跨平台）。"""
    skill_dir = os.path.abspath(skill_dir)
    skill_name = os.path.basename(skill_dir.rstrip("\\/"))
    files = []
    for root, dirs, names in os.walk(skill_dir):
        dirs[:] = [d for d in dirs if d not in SKIP_DIRS]
        for n in sorted(names):
            if n in SKIP_FILES:
                continue
            full = os.path.join(root, n)
            rel = os.path.relpath(full, skill_dir).replace(os.sep, "/")
            files.append((skill_name, rel, full))
    files.sort(key=lambda t: (t[0], t[1]))
    return skill_name, files


def main():
    here = os.path.dirname(os.path.abspath(__file__))
    default_skill = os.path.join(os.path.dirname(here), "skills", "remote")

    ap = argparse.ArgumentParser(description="把技能目录打成单个可搬迁的归档文件")
    ap.add_argument("skills", nargs="*", default=None,
                    help="技能目录（可多个）；默认 skills/remote")
    ap.add_argument("--out", default=os.path.join(os.path.dirname(here), "dist"),
                    help="输出目录（默认 <repo>/dist）")
    ap.add_argument("--name", default=None,
                    help="归档文件名（不含扩展名）；默认 remote-skill-<日期>")
    ap.add_argument("--list", action="store_true", help="只列出会打进去的文件，不写盘")
    args = ap.parse_args()

    targets = args.skills or [default_skill]
    entries = []
    for d in targets:
        if not os.path.isdir(d):
            sys.stderr.write("找不到技能目录: %s\n" % d)
            return 2
        name, files = collect(d)
        if not files:
            sys.stderr.write("技能目录是空的: %s\n" % d)
            return 2
        entries.append((name, files))

    if args.list:
        for name, files in entries:
            print("%s/  (%d 个文件)" % (name, len(files)))
            for _, rel, full in files:
                print("    %-40s %9d B" % (rel, os.path.getsize(full)))
        return 0

    stamp = datetime.now().strftime("%Y%m%d-%H%M")
    base = args.name or (
        (os.path.basename(targets[0].rstrip("\\/")) + "-skill-" + stamp)
        if len(targets) == 1 else ("skills-" + stamp)
    )
    os.makedirs(args.out, exist_ok=True)
    archive = os.path.join(args.out, base + ".zip")

    manifest = {
        "archiveVersion": ARCHIVE_VERSION,
        "created": datetime.now().astimezone().isoformat(timespec="seconds"),
        "packedBy": "pack-skill.py",
        "skills": [name for name, _ in entries],
        "files": [],
    }

    total = 0
    with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as z:
        for name, files in entries:
            for _, rel, full in files:
                size = os.path.getsize(full)
                digest = sha256_of(full)
                total += size
                manifest["files"].append(
                    {"skill": name, "path": rel, "bytes": size, "sha256": digest}
                )
                # 写进包里的路径 = <技能名>/<相对路径>，一律用 / 分隔
                z.write(full, arcname="%s/%s" % (name, rel))
        z.writestr("MANIFEST.json",
                   json.dumps(manifest, ensure_ascii=False, indent=2).encode("utf-8"))

    print("已打包 %d 个技能 / %d 个文件（%s）"
          % (len(entries), len(manifest["files"]), human(total)))
    print("归档: %s  (%s)" % (archive, human(os.path.getsize(archive))))
    print("下一步: 把这个文件送到目标主机，然后跑 unpack-skill.py")
    return 0


def human(n):
    for unit in ("B", "KB", "MB", "GB"):
        if n < 1024 or unit == "GB":
            return ("%d %s" % (n, unit)) if unit == "B" else ("%.1f %s" % (n, unit))
        n /= 1024.0


if __name__ == "__main__":
    sys.exit(main())
