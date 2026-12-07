#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""把 pack-skill.py 产出的归档还原到目标技能目录（Unpack 侧）。

与 Pack 配对使用。设计上的三条硬要求：

1. **先校验后落盘**——包内 MANIFEST 记了每个文件的 sha256；任何一件对不上
   就停止并指出是哪个文件，绝不写出一个「半套」的技能目录。
2. **不越界**——包内路径一律拒绝绝对路径与 `..`，解包只会在目标目录内动手。
3. **不静默覆盖**——目标已存在同名文件时报错并提示 `--force`；`--dry-run`
   可以先看会写哪些文件。

用法：
    py unpack-skill.py remote-skill-20260912-1130.zip
    py unpack-skill.py <包> --into D:\\code\\myproject\\.claude\\skills   # 解到某目录下
    py unpack-skill.py <包> --dry-run                                  # 只看不写
    py unpack-skill.py <包> --force                                    # 覆盖同名文件

默认目标：<包所在仓库>/.claude/skills/<技能名> —— Claude Code 的技能目录布局；别的场景用 --into 指定；
一个包里含多个技能时会各自解到该目录下。
"""

import argparse
import hashlib
import json
import os
import sys
import zipfile


def sha256_of_bytes(b):
    return hashlib.sha256(b).hexdigest()


def safe_rel(path):
    """把包内路径规整成安全的相对路径；越界返回 None。"""
    p = path.replace("\\", "/").strip("/")
    if not p or p.startswith("/") or ":" in p.split("/")[0]:
        return None
    parts = [x for x in p.split("/") if x not in ("", ".")]
    if any(x == ".." for x in parts):
        return None
    return "/".join(parts)


def main():
    ap = argparse.ArgumentParser(description="还原技能归档到目标技能目录")
    ap.add_argument("archive", help="pack-skill.py 产出的 .zip")
    ap.add_argument("--into", default=None,
                    help="目标父目录；默认 <仓库>/.claude/skills")
    ap.add_argument("--to", default=None,
                    help="直接指定某个技能的目标目录（包里只有一个技能时用）")
    ap.add_argument("--dry-run", action="store_true", help="只列出将写入的文件")
    ap.add_argument("--force", action="store_true", help="允许覆盖已存在的文件")
    args = ap.parse_args()

    if not os.path.isfile(args.archive):
        sys.stderr.write("找不到归档: %s\n" % args.archive)
        return 2

    here = os.path.dirname(os.path.abspath(__file__))
    default_into = os.path.join(os.path.dirname(here), ".claude", "skills")
    into = args.into or default_into

    try:
        z = zipfile.ZipFile(args.archive, "r")
    except zipfile.BadZipFile as e:
        sys.stderr.write("不是有效的 zip 归档: %s\n" % e)
        return 2

    with z:
        names = z.namelist()
        if "MANIFEST.json" not in names:
            sys.stderr.write("归档里没有 MANIFEST.json —— 不是 pack-skill.py 产出的包\n")
            return 2
        manifest = json.loads(z.read("MANIFEST.json").decode("utf-8"))

        skills = manifest.get("skills") or []
        print("归档版本 v%s，生成于 %s，含技能: %s"
              % (manifest.get("archiveVersion"), manifest.get("created"), ", ".join(skills)))

        # ---- 1) 全量校验（先校验，再决定落不落盘）----
        payload = []          # (技能名, 相对路径, 内容)
        problems = []
        for item in manifest.get("files", []):
            skill = item.get("skill") or (skills[0] if len(skills) == 1 else None)
            rel = safe_rel(item.get("path", ""))
            if skill is None or rel is None:
                problems.append("MANIFEST 里有无法解析的条目: %r" % item)
                continue
            arcname = "%s/%s" % (skill, rel)
            if arcname not in names:
                problems.append("包里缺少 MANIFEST 声明的文件: %s" % arcname)
                continue
            data = z.read(arcname)
            if len(data) != item.get("bytes"):
                problems.append("字节数不符: %s（包内 %d，声明 %s）"
                                % (arcname, len(data), item.get("bytes")))
                continue
            if sha256_of_bytes(data) != item.get("sha256"):
                problems.append("sha256 不符: %s" % arcname)
                continue
            payload.append((skill, rel, data))

        if problems:
            sys.stderr.write("校验失败，未写入任何文件：\n")
            for p in problems:
                sys.stderr.write("  - %s\n" % p)
            return 1
        print("校验通过：%d 个文件，合计 %d B" % (len(payload), sum(len(x[2]) for x in payload)))

        # ---- 2) 逐个算出落点，遇到冲突先整体报错 ----
        planned = []
        conflicts = []
        for skill, rel, data in payload:
            dest_dir = args.to if (args.to and len(skills) == 1) else os.path.join(into, skill)
            dest = os.path.join(dest_dir, rel.replace("/", os.sep))
            if os.path.exists(dest) and not args.force:
                conflicts.append(dest)
            planned.append((skill, rel, dest, data))

        if conflicts:
            sys.stderr.write("目标已存在同名文件（加 --force 覆盖）：\n")
            for c in conflicts[:10]:
                sys.stderr.write("  - %s\n" % c)
            if len(conflicts) > 10:
                sys.stderr.write("  ... 共 %d 个\n" % len(conflicts))
            return 1

        if args.dry_run:
            print("--dry-run：将写入以下文件")
            for skill, rel, dest, data in planned:
                print("  %-42s -> %s (%d B)" % (rel, dest, len(data)))
            return 0

        # ---- 3) 落盘 ----
        for skill, rel, dest, data in planned:
            os.makedirs(os.path.dirname(dest), exist_ok=True)
            with open(dest, "wb") as f:
                f.write(data)
        for skill in skills:
            dest_dir = args.to if (args.to and len(skills) == 1) else os.path.join(into, skill)
            n = sum(1 for s, _, _, _ in planned if s == skill)
            print("已还原技能 %s -> %s（%d 个文件）" % (skill, dest_dir, n))
        return 0


if __name__ == "__main__":
    sys.exit(main())
