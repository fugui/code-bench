#!/usr/bin/env python3
"""
archinfo.xlsx（系统软件架构表）六阶段幂等导入脚本。

支持：
1. 零三方依赖解析 .xlsx（优先 openpyxl，降级使用标准库 zipfile + xml.etree.ElementTree）与 .csv；
2. 数据清洗与 tbd/xx 占位符自动分流至 pending_review.csv；
3. 严格按「产品/系统 -> 子系统(SS) -> 代码仓(Repo) -> 功能组(FG) -> 功能模块(FM)」拓扑顺序幂等导入；
4. 默认 --dry-run 只读对比输出计划，确认后传入 --apply 落库。
"""

from __future__ import annotations

import argparse
import csv
import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET
import zipfile
from typing import Any, Dict, List, Optional, Tuple

IDENTIFIER_RE = re.compile(r"^[A-Z0-9_-]+$")
ARTIFACT_SEG_RE = re.compile(r"^[A-Za-z0-9_.\-]+:(SCH|LCH|MCH|DHH)(,(SCH|LCH|MCH|DHH))*$")
FD_CODE_RE = re.compile(r"^FD\d{4}$")

COL_SS = "SS"
COL_FG = "FG"
COL_FM = "FM模块名称"
COL_DESC = "FM功能职责"
COL_REPO_PATH = "代码仓项目完整路径"
COL_PROJECT_ID = "代码仓Project ID"
COL_BUILD_DIR = "代码目录"
COL_ARTIFACTS = "构建产物"
COL_FD = "所属FD"

REQUIRED_COLUMNS = [COL_SS, COL_FG, COL_FM]


def _col_letters_to_index(ref: str) -> int:
    letters = "".join(ch for ch in ref if ch.isalpha()).upper()
    idx = 0
    for ch in letters:
        idx = idx * 26 + (ord(ch) - ord("A") + 1)
    return max(idx - 1, 0)


def read_xlsx_stdlib(file_path: str, sheet_name: str = "系统软件架构") -> List[Dict[str, str]]:
    """使用 Python 标准库解析 .xlsx 指定工作表，严格按单元格坐标对齐列。"""
    ns_main = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
    ns_rel = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"

    with zipfile.ZipFile(file_path, "r") as zf:
        # 1. 解析 sharedStrings.xml
        shared_strings: List[str] = []
        if "xl/sharedStrings.xml" in zf.namelist():
            sst_root = ET.fromstring(zf.read("xl/sharedStrings.xml"))
            for si in sst_root.findall(f"{{{ns_main}}}si"):
                parts = [t.text or "" for t in si.iter(f"{{{ns_main}}}t")]
                shared_strings.append("".join(parts))

        # 2. 解析 workbook.xml 与 rels 定位目标 sheet 文件路径
        wb_root = ET.fromstring(zf.read("xl/workbook.xml"))
        rels_root = ET.fromstring(zf.read("xl/_rels/workbook.xml.rels"))
        rel_map: Dict[str, str] = {}
        for rel in rels_root:
            rid = rel.attrib.get("Id", "")
            target = rel.attrib.get("Target", "").lstrip("/")
            if not target.startswith("xl/"):
                target = "xl/" + target
            rel_map[rid] = target

        target_sheet_path: Optional[str] = None
        first_sheet_path: Optional[str] = None
        for sheet_el in wb_root.iter(f"{{{ns_main}}}sheet"):
            name = sheet_el.attrib.get("name", "")
            rid = sheet_el.attrib.get(f"{{{ns_rel}}}id", "")
            resolved = rel_map.get(rid)
            if first_sheet_path is None and resolved:
                first_sheet_path = resolved
            if name == sheet_name and resolved:
                target_sheet_path = resolved
                break

        sheet_path = target_sheet_path or first_sheet_path
        if not sheet_path or sheet_path not in zf.namelist():
            raise ValueError(f"无法在 {file_path} 中定位工作表 {sheet_name!r}")

        # 3. 解析工作表行与单元格
        sheet_root = ET.fromstring(zf.read(sheet_path))
        raw_rows: List[List[str]] = []
        for row_el in sheet_root.iter(f"{{{ns_main}}}row"):
            row_cells: Dict[int, str] = {}
            max_col = -1
            for c_el in row_el.findall(f"{{{ns_main}}}c"):
                ref = c_el.attrib.get("r", "")
                col_idx = _col_letters_to_index(ref) if ref else (max_col + 1)
                max_col = max(max_col, col_idx)
                cell_type = c_el.attrib.get("t", "")

                val = ""
                if cell_type == "s":
                    v_el = c_el.find(f"{{{ns_main}}}v")
                    if v_el is not None and v_el.text is not None:
                        s_idx = int(v_el.text)
                        if 0 <= s_idx < len(shared_strings):
                            val = shared_strings[s_idx]
                elif cell_type == "inlineStr":
                    is_el = c_el.find(f"{{{ns_main}}}is")
                    if is_el is not None:
                        val = "".join(t.text or "" for t in is_el.iter(f"{{{ns_main}}}t"))
                else:
                    v_el = c_el.find(f"{{{ns_main}}}v")
                    if v_el is not None and v_el.text is not None:
                        val = v_el.text
                row_cells[col_idx] = val

            if max_col >= 0:
                raw_rows.append([row_cells.get(i, "") for i in range(max_col + 1)])

    if not raw_rows:
        return []

    headers = [h.strip() for h in raw_rows[0]]
    records: List[Dict[str, str]] = []
    for row_idx, values in enumerate(raw_rows[1:], start=2):
        if all(str(v).strip() == "" for v in values):
            continue
        item: Dict[str, str] = {"_row_num": str(row_idx)}
        for col_i, header in enumerate(headers):
            if not header:
                continue
            item[header] = str(values[col_i] if col_i < len(values) else "").strip()
        records.append(item)
    return records


def load_archinfo_rows(file_path: str, sheet_name: str = "系统软件架构") -> List[Dict[str, str]]:
    """加载 .xlsx 或 .csv 架构表行数据。"""
    lower = file_path.lower()
    if lower.endswith(".csv"):
        raw = open(file_path, "rb").read()
        text = None
        for enc in ("utf-8-sig", "utf-8", "gb18030"):
            try:
                text = raw.decode(enc)
                break
            except UnicodeDecodeError:
                continue
        if text is None:
            raise ValueError("无法识别 CSV 文件编码")
        reader = csv.DictReader(text.splitlines())
        rows: List[Dict[str, str]] = []
        for idx, rec in enumerate(reader, start=2):
            cleaned = {str(k).strip(): str(v or "").strip() for k, v in rec.items() if k is not None}
            cleaned["_row_num"] = str(idx)
            rows.append(cleaned)
        return rows

    try:
        import openpyxl  # type: ignore

        wb = openpyxl.load_workbook(file_path, read_only=True, data_only=True)
        ws = wb[sheet_name] if sheet_name in wb.sheetnames else wb.active
        it = ws.iter_rows(values_only=True)
        header_row = next(it, None)
        if not header_row:
            return []
        headers = [str(h or "").strip() for h in header_row]
        rows = []
        for idx, vals in enumerate(it, start=2):
            if all(v is None or str(v).strip() == "" for v in vals):
                continue
            item = {"_row_num": str(idx)}
            for col_i, h in enumerate(headers):
                if h:
                    item[h] = str(vals[col_i] if col_i < len(vals) and vals[col_i] is not None else "").strip()
            rows.append(item)
        return rows
    except ImportError:
        return read_xlsx_stdlib(file_path, sheet_name=sheet_name)


def clean_rel_segment(seg: str) -> Tuple[str, Optional[str]]:
    s = seg.strip()
    while s.startswith("./") or s.startswith("/"):
        if s.startswith("./"):
            s = s[2:].strip()
        elif s.startswith("/"):
            s = s[1:].strip()
    if s == "." or s == "":
        return "", None
    if ".." in s.split("/"):
        return "", "代码目录不允许包含 '..'"
    return s.rstrip("/"), None


def normalize_build_dir(raw: str) -> Tuple[str, Optional[str]]:
    raw = (raw or "").strip()
    if not raw:
        return "", None
    cleaned: List[str] = []
    for part in raw.split(";"):
        seg, err = clean_rel_segment(part)
        if err:
            return "", err
        if seg:
            cleaned.append(seg)
    result = ";".join(cleaned)
    if len(result) > 255:
        return "", "代码目录长度超过 255 字符"
    return result, None


def normalize_artifacts(raw: str) -> Tuple[str, Optional[str]]:
    raw = (raw or "").strip()
    if not raw:
        return "", None
    cleaned: List[str] = []
    for part in raw.split(";"):
        seg = part.strip()
        if not seg:
            continue
        if not ARTIFACT_SEG_RE.match(seg):
            return "", f"构建产物格式非法: {seg}"
        arches = seg.split(":", 1)[1].split(",")
        if len(arches) != len(set(arches)):
            return "", f"构建产物存在重复后缀: {seg}"
        cleaned.append(seg)
    return ";".join(cleaned), None


def normalize_fd_code(raw: str) -> Tuple[str, Optional[str]]:
    code = (raw or "").strip().upper()
    if not code:
        return "", None
    if not FD_CODE_RE.match(code):
        return "", f"所属FD格式非法: {code}"
    return code, None


def clean_and_triage_rows(raw_rows: List[Dict[str, str]]) -> Tuple[List[Dict[str, str]], List[Dict[str, str]]]:
    """清洗原始行，返回 (valid_rows, pending_rows)。"""
    valid_rows: List[Dict[str, str]] = []
    pending_rows: List[Dict[str, str]] = []

    for row in raw_rows:
        row_num = row.get("_row_num", "")
        ss_raw = row.get(COL_SS, "").strip()
        fg_raw = row.get(COL_FG, "").strip()
        fm_raw = row.get(COL_FM, "").strip()
        desc = row.get(COL_DESC, "").strip()
        repo_path = row.get(COL_REPO_PATH, "").strip().strip("/")
        project_id = row.get(COL_PROJECT_ID, "").strip()
        build_dir_raw = row.get(COL_BUILD_DIR, "").strip()
        artifacts_raw = row.get(COL_ARTIFACTS, "").strip()
        fd_raw = row.get(COL_FD, "").strip()

        reasons: List[str] = []

        if not ss_raw or not fg_raw or not fm_raw:
            reasons.append("SS/FG/FM模块名称存在空值")

        for field_name, val in ((COL_SS, ss_raw), (COL_FG, fg_raw), (COL_FM, fm_raw)):
            if "xx" in val:
                reasons.append(f"{field_name}含小写xx占位符")
            if "tbd" in val.lower():
                reasons.append(f"{field_name}含tbd占位符")
            upper_val = val.upper()
            if val and not IDENTIFIER_RE.match(upper_val):
                reasons.append(f"{field_name}标识格式非法({val})")

        for field_name, val in ((COL_BUILD_DIR, build_dir_raw), (COL_ARTIFACTS, artifacts_raw)):
            if "tbd" in val.lower():
                reasons.append(f"{field_name}含tbd占位符")

        build_dir, bd_err = normalize_build_dir(build_dir_raw)
        if bd_err:
            reasons.append(bd_err)

        artifacts, art_err = normalize_artifacts(artifacts_raw)
        if art_err:
            reasons.append(art_err)

        fd_code, fd_err = normalize_fd_code(fd_raw)
        if fd_err:
            reasons.append(fd_err)

        if reasons:
            pending_rows.append({
                "row_num": row_num,
                "reason": "; ".join(reasons),
                COL_SS: ss_raw,
                COL_FG: fg_raw,
                COL_FM: fm_raw,
                COL_REPO_PATH: repo_path,
                COL_PROJECT_ID: project_id,
                COL_BUILD_DIR: build_dir_raw,
                COL_ARTIFACTS: artifacts_raw,
                COL_FD: fd_raw,
            })
            continue

        subdir = build_dir if (build_dir and ";" not in build_dir) else ""
        valid_rows.append({
            "row_num": row_num,
            "ss": ss_raw.upper(),
            "fg": fg_raw.upper(),
            "fm": fm_raw.upper(),
            "description": desc,
            "repo_path": repo_path,
            "project_id": project_id,
            "build_dir": build_dir,
            "subdirectory": subdir,
            "artifacts": artifacts,
            "fd_code": fd_code,
        })

    return valid_rows, pending_rows


def write_pending_csv(path: str, pending_rows: List[Dict[str, str]]) -> None:
    fieldnames = [
        "row_num", "reason", COL_SS, COL_FG, COL_FM,
        COL_REPO_PATH, COL_PROJECT_ID, COL_BUILD_DIR, COL_ARTIFACTS, COL_FD,
    ]
    with open(path, "w", encoding="utf-8-sig", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=fieldnames)
        writer.writeheader()
        for r in pending_rows:
            writer.writerow(r)


class CodeBenchClient:
    def __init__(self, base_url: str, token: str = ""):
        self.base_url = base_url.rstrip("/")
        self.token = token

    def request(self, method: str, path: str, payload: Optional[Dict[str, Any]] = None) -> Any:
        url = f"{self.base_url}{path}"
        headers = {"Content-Type": "application/json"}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        data = json.dumps(payload).encode("utf-8") if payload is not None else None
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=30) as resp:
                raw = resp.read().decode("utf-8")
                return json.loads(raw) if raw else {}
        except urllib.error.HTTPError as e:
            body = e.read().decode("utf-8", errors="replace")
            raise RuntimeError(f"HTTP {e.code} {method} {path}: {body}") from e

    def login(self, username: str, password: str) -> None:
        resp = self.request("POST", "/api/login", {"username": username, "password": password})
        token = resp.get("token")
        if not token:
            raise RuntimeError("登录响应未返回 token")
        self.token = token


def build_repo_url(repo_path: str, prefix: str) -> str:
    if "://" in repo_path or "@" in repo_path:
        return repo_path
    clean = repo_path.strip("/")
    if not clean.endswith(".git"):
        clean = f"{clean}.git"
    return f"{prefix.rstrip('/')}/{clean}"


def normalize_repo_key(url_or_path: str) -> str:
    s = (url_or_path or "").strip()
    if not s:
        return ""
    if s.endswith(".git"):
        s = s[:-4]
    for pref in ("ssh://", "https://", "http://"):
        if s.startswith(pref):
            s = s[len(pref):]
            break
    if "@" in s and "/" in s:
        # 去掉 host 部分
        idx = s.find("/")
        if idx != -1:
            s = s[idx + 1:]
    return s.strip("/").lower()


def resolve_default_department_id(dept_list: List[Dict[str, Any]], default_dept: str) -> Optional[int]:
    """按 dept_code -> dept_path -> 唯一 name 解析默认部门 ID；未指定时不回退 dept_list[0]，多义或未命中抛 ValueError。"""
    target = (default_dept or "").strip()
    if not target:
        return None

    for d in dept_list:
        if d.get("dept_code") and str(d.get("dept_code")).strip() == target:
            return d.get("id")

    for d in dept_list:
        if d.get("dept_path") and str(d.get("dept_path")).strip() == target:
            return d.get("id")

    name_matches = [d for d in dept_list if str(d.get("name") or "").strip() == target]
    if len(name_matches) == 1:
        return name_matches[0].get("id")
    if len(name_matches) > 1:
        raise ValueError(f"--default-dept {target!r} 匹配到多个同名部门，请改用完整 dept_path 或 dept_code 消歧")
    raise ValueError(f"--default-dept {target!r} 在系统中不存在")


def run_import(
    file_path: str,
    base_url: str,
    sheet_name: str = "系统软件架构",
    token: str = "",
    username: str = "",
    password: str = "",
    product_code: str = "PRODUCT_A",
    product_name_cn: str = "产品 A",
    product_name_en: str = "Product A",
    default_owner: str = "",
    default_dept: str = "",
    repo_url_prefix: str = "ssh://git@code.internal",
    pending_out: str = "pending_review.csv",
    apply: bool = False,
) -> Dict[str, Any]:
    raw_rows = load_archinfo_rows(file_path, sheet_name=sheet_name)
    valid_rows, pending_rows = clean_and_triage_rows(raw_rows)

    if pending_rows:
        write_pending_csv(pending_out, pending_rows)

    client = CodeBenchClient(base_url, token=token)
    if not token and username and password:
        client.login(username, password)

    elements: List[Dict[str, Any]] = client.request("GET", "/api/arch-elements") or []
    repos_resp = client.request("GET", "/api/repos?pageSize=10000") or {}
    existing_repos: List[Dict[str, Any]] = repos_resp.get("items") or []

    default_dept_id: Optional[int] = None
    default_owner_id: Optional[int] = None
    if apply:
        depts = client.request("GET", "/api/departments") or []
        dept_list = depts if isinstance(depts, list) else (depts.get("items") or [])
        default_dept_id = resolve_default_department_id(dept_list, default_dept)

        users_resp = client.request("GET", "/api/users?pageSize=10000") or {}
        user_list = users_resp if isinstance(users_resp, list) else (users_resp.get("items") or [])
        if default_owner:
            for u in user_list:
                if default_owner in (u.get("employee_id"), u.get("email"), u.get("name"), u.get("username")):
                    default_owner_id = u.get("id")
                    break
        if default_owner_id is None and user_list:
            default_owner_id = user_list[0].get("id")

    stats = {
        "to_create": 0,
        "to_update": 0,
        "unchanged": 0,
        "pending_review": len(pending_rows),
        "mode": "apply" if apply else "dry-run",
    }

    # 虚拟 ID 分配器（用于 dry-run 下推演尚未落库节点的父子引用）
    next_virtual_id = -1

    def alloc_vid() -> int:
        nonlocal next_virtual_id
        v = next_virtual_id
        next_virtual_id -= 1
        return v

    def upsert_arch(
        existing: Optional[Dict[str, Any]],
        payload: Dict[str, Any],
        check_fields: Tuple[str, ...],
    ) -> Dict[str, Any]:
        if existing is None:
            stats["to_create"] += 1
            if apply:
                created = client.request("POST", "/api/arch-elements", payload)
                elements.append(created)
                return created
            sim = {**payload, "id": alloc_vid()}
            elements.append(sim)
            return sim

        changed: Dict[str, Any] = {}
        for k in check_fields:
            new_val = payload.get(k)
            old_val = existing.get(k)
            if (new_val or "") != (old_val or ""):
                changed[k] = new_val
        if not changed:
            stats["unchanged"] += 1
            return existing

        stats["to_update"] += 1
        if apply and existing.get("id", 0) > 0:
            updated = client.request("PATCH", f"/api/arch-elements/{existing['id']}", changed)
            existing.update(updated)
            return updated
        existing.update(changed)
        return existing

    # ── Stage 2: 锚定顶层 Product ──
    prod_code = product_code.strip().upper()
    prod_node = next(
        (el for el in elements if el.get("type") == "product" and str(el.get("identifier", "")).upper() == prod_code),
        None,
    )
    prod_node = upsert_arch(
        prod_node,
        {
            "identifier": prod_code,
            "name_cn": product_name_cn.strip() or prod_code,
            "name_en": product_name_en.strip() or prod_code,
            "type": "product",
            "parent_id": None,
        },
        ("name_cn", "name_en"),
    )
    prod_id = prod_node["id"]

    # ── Stage 3: 导入 SS 子系统（按 parent_id = prod_id 作用域幂等） ──
    ss_map: Dict[str, Dict[str, Any]] = {}
    unique_ss = sorted({r["ss"] for r in valid_rows})
    for ss_code in unique_ss:
        existing_ss = next(
            (
                el for el in elements
                if el.get("type") == "subsystem"
                and el.get("parent_id") == prod_id
                and str(el.get("identifier", "")).upper() == ss_code
            ),
            None,
        )
        node = upsert_arch(
            existing_ss,
            {
                "identifier": ss_code,
                "name_cn": ss_code,
                "name_en": ss_code,
                "type": "subsystem",
                "parent_id": prod_id,
            },
            ("identifier",),
        )
        ss_map[ss_code] = node

    # ── Stage 4: 导入代码仓（已先建 SS，无死锁，传 product_id + subsystem_id） ──
    repo_by_path: Dict[str, Dict[str, Any]] = {}
    repo_by_pid: Dict[str, Dict[str, Any]] = {}
    for r in existing_repos:
        if r.get("project_id"):
            repo_by_pid[str(r["project_id"]).strip()] = r
        for field in ("name", "url", "http_url"):
            k = normalize_repo_key(str(r.get(field) or ""))
            if k:
                repo_by_path[k] = r

    unique_repos: Dict[str, Tuple[str, str]] = {}
    for r in valid_rows:
        rp = r["repo_path"]
        if not rp:
            continue
        if rp not in unique_repos:
            unique_repos[rp] = (r["ss"], r["project_id"])

    resolved_repo_ids: Dict[str, int] = {}
    for rp, (ss_code, pid) in sorted(unique_repos.items()):
        ss_node = ss_map[ss_code]
        norm_key = normalize_repo_key(rp)
        existing_repo = (pid and repo_by_pid.get(pid)) or repo_by_path.get(norm_key)
        if existing_repo is not None:
            resolved_repo_ids[rp] = existing_repo["id"]
            if existing_repo.get("subsystem_id") != ss_node["id"] and ss_node["id"] > 0:
                stats["to_update"] += 1
                if apply:
                    client.request(
                        "PATCH",
                        f"/api/repos/{existing_repo['id']}",
                        {
                            "product_id": prod_id,
                            "subsystem_id": ss_node["id"],
                            "service_group": ss_code,
                        },
                    )
            else:
                stats["unchanged"] += 1
            continue

        stats["to_create"] += 1
        if apply:
            repo_payload: Dict[str, Any] = {
                "name": rp,
                "url": build_repo_url(rp, repo_url_prefix),
                "branch": "master",
                "product_id": prod_id,
                "subsystem_id": ss_node["id"],
                "service_group": ss_code,
            }
            if pid:
                repo_payload["project_id"] = pid
            if default_dept_id is not None:
                repo_payload["department_id"] = default_dept_id
            if default_owner_id is not None:
                repo_payload["owner_id"] = default_owner_id
            created_repo = client.request("POST", "/api/repos", repo_payload)
            resolved_repo_ids[rp] = created_repo["id"]
            repo_by_path[norm_key] = created_repo
        else:
            vid = alloc_vid()
            resolved_repo_ids[rp] = vid

    # ── Stage 5: 导入 FG 功能组（按 subsystem_id + identifier 幂等） ──
    fg_map: Dict[Tuple[str, str], Dict[str, Any]] = {}
    unique_fgs = sorted({(r["ss"], r["fg"]) for r in valid_rows})
    for ss_code, fg_code in unique_fgs:
        ss_node = ss_map[ss_code]
        ss_id = ss_node["id"]
        existing_fg = next(
            (
                el for el in elements
                if el.get("type") == "group"
                and el.get("parent_id") == ss_id
                and str(el.get("identifier", "")).upper() == fg_code
            ),
            None,
        )
        node = upsert_arch(
            existing_fg,
            {
                "identifier": fg_code,
                "name_cn": fg_code,
                "name_en": fg_code,
                "type": "group",
                "parent_id": ss_id,
            },
            ("identifier",),
        )
        fg_map[(ss_code, fg_code)] = node

    # ── Stage 6: 导入 FM 功能模块（在当前产品子树内按 identifier 幂等） ──
    elem_by_id = {el["id"]: el for el in elements if "id" in el}

    def root_product_of(el: Dict[str, Any]) -> Optional[int]:
        cur = el
        seen = set()
        while cur and cur.get("id") not in seen:
            seen.add(cur.get("id"))
            if cur.get("type") == "product":
                return cur.get("id")
            pid = cur.get("parent_id")
            if not pid:
                return None
            cur = elem_by_id.get(pid)  # type: ignore[assignment]
        return None

    for r in valid_rows:
        fg_node = fg_map[(r["ss"], r["fg"])]
        fg_id = fg_node["id"]
        repo_id = resolved_repo_ids.get(r["repo_path"]) if r["repo_path"] else None

        # 刷新局部索引以便感知同轮新增
        for el in elements:
            if "id" in el:
                elem_by_id[el["id"]] = el

        existing_fm = next(
            (
                el for el in elements
                if el.get("type") == "module"
                and str(el.get("identifier", "")).upper() == r["fm"]
                and root_product_of(el) == prod_id
            ),
            None,
        )
        fm_payload: Dict[str, Any] = {
            "identifier": r["fm"],
            "name_cn": r["fm"],
            "name_en": r["fm"],
            "type": "module",
            "parent_id": fg_id,
            "repo_id": repo_id if (repo_id is not None and repo_id > 0) else None,
            "build_dir": r["build_dir"],
            "subdirectory": r["subdirectory"],
            "artifacts": r["artifacts"],
            "fd_code": r["fd_code"],
            "description": r["description"],
        }
        if existing_fm is not None and repo_id is not None and repo_id < 0:
            # dry-run 下若仓库尚未创建，不因虚拟负数 ID 误报 repo_id 差异
            fm_payload["repo_id"] = existing_fm.get("repo_id")

        upsert_arch(
            existing_fm,
            fm_payload,
            ("parent_id", "repo_id", "build_dir", "subdirectory", "artifacts", "fd_code", "description"),
        )

    return stats


def main() -> int:
    parser = argparse.ArgumentParser(description="archinfo.xlsx 六阶段幂等导入脚本")
    parser.add_argument("--file", required=True, help="archinfo.xlsx 或 .csv 文件路径")
    parser.add_argument("--sheet", default="系统软件架构", help="Excel 工作表名称")
    parser.add_argument("--base-url", default="http://127.0.0.1:8000", help="code-bench 服务地址")
    parser.add_argument("--token", default=os.environ.get("CODE_BENCH_TOKEN", ""), help="JWT Token")
    parser.add_argument("--username", default="", help="管理员登录用户名/邮箱")
    parser.add_argument("--password", default="", help="管理员登录密码")
    parser.add_argument("--product-code", default="PRODUCT_A", help="顶层产品/系统标识")
    parser.add_argument("--product-name-cn", default="产品 A", help="顶层产品中文名")
    parser.add_argument("--product-name-en", default="Product A", help="顶层产品英文名")
    parser.add_argument("--default-owner", default="", help="新建代码仓默认责任人")
    parser.add_argument("--default-dept", default="", help="新建代码仓默认部门名称")
    parser.add_argument("--repo-url-prefix", default="ssh://git@code.internal", help="相对路径代码仓 URL 前缀")
    parser.add_argument("--pending-out", default="pending_review.csv", help="待人工补录行输出文件")
    parser.add_argument("--apply", action="store_true", help="确认执行落库（默认干跑 dry-run）")

    args = parser.parse_args()
    stats = run_import(
        file_path=args.file,
        base_url=args.base_url,
        sheet_name=args.sheet,
        token=args.token,
        username=args.username,
        password=args.password,
        product_code=args.product_code,
        product_name_cn=args.product_name_cn,
        product_name_en=args.product_name_en,
        default_owner=args.default_owner,
        default_dept=args.default_dept,
        repo_url_prefix=args.repo_url_prefix,
        pending_out=args.pending_out,
        apply=args.apply,
    )
    print(json.dumps(stats, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
