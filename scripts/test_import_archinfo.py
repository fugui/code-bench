#!/usr/bin/env python3
import csv
import http.server
import json
import os
import sys
import tempfile
import threading
import unittest
import zipfile
from typing import Any, Dict, List
from xml.sax.saxutils import escape

SCRIPT_DIR = os.path.dirname(os.path.abspath(__file__))
if SCRIPT_DIR not in sys.path:
    sys.path.insert(0, SCRIPT_DIR)

import import_archinfo  # noqa: E402


def build_minimal_xlsx(path: str, sheet_name: str, rows: List[List[str]]) -> None:
    """使用标准库 zipfile 动态生成带 sharedStrings 与稀疏空单元格的真实 .xlsx 测试文件。"""
    strings: List[str] = []
    str_idx: Dict[str, int] = {}

    def intern(val: str) -> int:
        if val not in str_idx:
            str_idx[val] = len(strings)
            strings.append(val)
        return str_idx[val]

    def col_letter(idx: int) -> str:
        res = ""
        n = idx + 1
        while n > 0:
            n, rem = divmod(n - 1, 26)
            res = chr(65 + rem) + res
        return res

    row_xml_parts: List[str] = []
    for r_idx, row in enumerate(rows, start=1):
        cells_xml: List[str] = []
        for c_idx, val in enumerate(row):
            if val == "" and r_idx > 1:
                # 故意跳过空单元格以验证列坐标对齐
                continue
            s_i = intern(val)
            ref = f"{col_letter(c_idx)}{r_idx}"
            cells_xml.append(f'<c r="{ref}" t="s"><v>{s_i}</v></c>')
        row_xml_parts.append(f'<row r="{r_idx}">{"".join(cells_xml)}</row>')

    sheet_xml = (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
        f'<sheetData>{"".join(row_xml_parts)}</sheetData>'
        "</worksheet>"
    )
    sst_items = "".join(f"<si><t>{escape(s)}</t></si>" for s in strings)
    sst_xml = (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        f'<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="{len(strings)}" uniqueCount="{len(strings)}">'
        f"{sst_items}</sst>"
    )
    wb_xml = (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" '
        'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">'
        f'<sheets><sheet name="{escape(sheet_name)}" sheetId="1" r:id="rId1"/></sheets>'
        "</workbook>"
    )
    rels_xml = (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
        '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>'
        "</Relationships>"
    )
    content_types = (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
        '<Default Extension="rels" ContentType="application/vnd.openxmlformats-officedocument.relationships+xml"/>'
        '<Default Extension="xml" ContentType="application/xml"/>'
        '<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>'
        '<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>'
        '<Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>'
        "</Types>"
    )
    root_rels = (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
        '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>'
        "</Relationships>"
    )

    with zipfile.ZipFile(path, "w") as zf:
        zf.writestr("[Content_Types].xml", content_types)
        zf.writestr("_rels/.rels", root_rels)
        zf.writestr("xl/workbook.xml", wb_xml)
        zf.writestr("xl/_rels/workbook.xml.rels", rels_xml)
        zf.writestr("xl/sharedStrings.xml", sst_xml)
        zf.writestr("xl/worksheets/sheet1.xml", sheet_xml)


class MockCodeBenchState:
    def __init__(self) -> None:
        self.elements: List[Dict[str, Any]] = []
        self.repos: List[Dict[str, Any]] = []
        self.next_elem_id = 1
        self.next_repo_id = 1
        self.write_calls: List[str] = []


def start_mock_server(state: MockCodeBenchState):
    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
            return

        def _send_json(self, code: int, data: Any) -> None:
            body = json.dumps(data).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self) -> None:  # noqa: N802
            if self.path.startswith("/api/arch-elements"):
                self._send_json(200, state.elements)
            elif self.path.startswith("/api/repos"):
                self._send_json(200, {"items": state.repos, "total": len(state.repos)})
            elif self.path.startswith("/api/departments"):
                self._send_json(200, [{"id": 1, "name": "基础架构部"}])
            elif self.path.startswith("/api/users"):
                self._send_json(200, {"items": [{"id": 1, "employee_id": "admin", "name": "管理员"}]})
            else:
                self._send_json(404, {"error": "not found"})

        def do_POST(self) -> None:  # noqa: N802
            length = int(self.headers.get("Content-Length", "0"))
            payload = json.loads(self.rfile.read(length).decode("utf-8"))
            state.write_calls.append(f"POST {self.path}")
            if self.path == "/api/arch-elements":
                # 强制检查先建父节点再建子节点
                pid = payload.get("parent_id")
                if payload["type"] != "product":
                    if not pid or not any(el["id"] == pid for el in state.elements):
                        self._send_json(400, {"error": "父节点不存在"})
                        return
                node = {**payload, "id": state.next_elem_id}
                state.next_elem_id += 1
                state.elements.append(node)
                self._send_json(201, node)
            elif self.path == "/api/repos":
                # 强制检查 subsystem 必须先存在（验证无死锁导入顺序）
                sub_id = payload.get("subsystem_id")
                if not sub_id or not any(el["id"] == sub_id and el["type"] == "subsystem" for el in state.elements):
                    self._send_json(400, {"error": "子系统不存在，不能导入代码仓"})
                    return
                repo = {**payload, "id": state.next_repo_id}
                state.next_repo_id += 1
                state.repos.append(repo)
                self._send_json(201, repo)
            else:
                self._send_json(404, {"error": "not found"})

        def do_PATCH(self) -> None:  # noqa: N802
            length = int(self.headers.get("Content-Length", "0"))
            payload = json.loads(self.rfile.read(length).decode("utf-8"))
            state.write_calls.append(f"PATCH {self.path}")
            if self.path.startswith("/api/arch-elements/"):
                eid = int(self.path.rsplit("/", 1)[-1])
                for el in state.elements:
                    if el["id"] == eid:
                        el.update(payload)
                        self._send_json(200, el)
                        return
                self._send_json(404, {"error": "not found"})
            else:
                self._send_json(404, {"error": "not found"})

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server


class ImportArchinfoTest(unittest.TestCase):
    def test_xlsx_reader_cleaning_and_idempotent_pipeline(self) -> None:
        headers = [
            "SS", "FG", "FM模块名称", "FM功能职责",
            "代码仓项目完整路径", "代码仓Project ID", "代码目录", "构建产物", "所属FD",
        ]
        rows = [
            headers,
            # 1. 带空格、./ 前缀、复合后缀 SCH,LCH、FD0102
            [
                " AUTH ", " CORE ", " MOD_LOGIN ", " 登录核心职责 ",
                "LT-XY/SW/auth", "101", "./services/login", "liblogin:SCH,LCH; login_cli:DHH", "fd0102",
            ],
            # 2. 同仓多路径代码目录（不应回填 subdirectory）、缺 FD、缺产物
            [
                "AUTH", "CORE", "MOD_MULTI", "",
                "LT-XY/SW/auth", "101", "/dir_a; ./dir_b/sub/", "", "",
            ],
            # 3. 含小写 xx 占位符 → 分流 pending_review.csv
            [
                "AUTH", "CORE", "SDxxD", "占位符行",
                "LT-XY/SW/auth", "101", "./sd", "sd:SCH", "FD0102",
            ],
            # 4. 构建产物含 tbd 占位符 → 分流 pending_review.csv
            [
                "AUTH", "CORE", "MOD_TBD", "待定产物",
                "LT-XY/SW/auth", "101", "./tbd_dir", "tbd:SCH", "",
            ],
        ]

        with tempfile.TemporaryDirectory() as tmpdir:
            xlsx_path = os.path.join(tmpdir, "archinfo.xlsx")
            pending_csv = os.path.join(tmpdir, "pending_review.csv")
            build_minimal_xlsx(xlsx_path, "系统软件架构", rows)

            state = MockCodeBenchState()
            server = start_mock_server(state)
            try:
                base_url = f"http://127.0.0.1:{server.server_port}"

                # 1. dry-run：零写请求，准确统计待创建数与待审核分流数
                dry_stats = import_archinfo.run_import(
                    file_path=xlsx_path,
                    base_url=base_url,
                    pending_out=pending_csv,
                    apply=False,
                )
                self.assertEqual(dry_stats["mode"], "dry-run")
                self.assertEqual(dry_stats["pending_review"], 2)
                # product(1) + ss(1) + repo(1) + fg(1) + fm(2) = 6
                self.assertEqual(dry_stats["to_create"], 6)
                self.assertEqual(len(state.write_calls), 0)
                self.assertEqual(len(state.elements), 0)

                # 验证 pending_review.csv 内容
                with open(pending_csv, "r", encoding="utf-8-sig") as f:
                    pending_records = list(csv.DictReader(f))
                self.assertEqual(len(pending_records), 2)
                self.assertEqual(pending_records[0]["FM模块名称"], "SDxxD")
                self.assertEqual(pending_records[1]["FM模块名称"], "MOD_TBD")

                # 2. apply：按六阶段无死锁导入
                apply_stats = import_archinfo.run_import(
                    file_path=xlsx_path,
                    base_url=base_url,
                    pending_out=pending_csv,
                    apply=True,
                )
                self.assertEqual(apply_stats["mode"], "apply")
                self.assertEqual(apply_stats["to_create"], 6)
                self.assertEqual(len(state.repos), 1)
                self.assertEqual(len(state.elements), 5)  # 1 product + 1 ss + 1 fg + 2 fm

                mod_login = next(e for e in state.elements if e["identifier"] == "MOD_LOGIN")
                self.assertEqual(mod_login["build_dir"], "services/login")
                self.assertEqual(mod_login["subdirectory"], "services/login")
                self.assertEqual(mod_login["artifacts"], "liblogin:SCH,LCH;login_cli:DHH")
                self.assertEqual(mod_login["fd_code"], "FD0102")
                self.assertEqual(mod_login["repo_id"], 1)

                mod_multi = next(e for e in state.elements if e["identifier"] == "MOD_MULTI")
                self.assertEqual(mod_multi["build_dir"], "dir_a;dir_b/sub")
                self.assertEqual(mod_multi["subdirectory"], "")

                # 3. 二次重跑 apply：100% 幂等，0 创建 0 修改
                prev_writes = len(state.write_calls)
                rerun_stats = import_archinfo.run_import(
                    file_path=xlsx_path,
                    base_url=base_url,
                    pending_out=pending_csv,
                    apply=True,
                )
                self.assertEqual(rerun_stats["to_create"], 0)
                self.assertEqual(rerun_stats["to_update"], 0)
                self.assertEqual(rerun_stats["unchanged"], 6)
                self.assertEqual(len(state.write_calls), prev_writes)
            finally:
                server.shutdown()
                server.server_close()

    def test_resolve_default_department_id_disambiguation(self) -> None:
        depts = [
            {"id": 1, "name": "公司", "dept_code": "D1", "dept_path": "公司"},
            {"id": 2, "name": "软件系统组", "dept_code": "D201", "dept_path": "公司/一部/软件系统组"},
            {"id": 3, "name": "软件系统组", "dept_code": "D301", "dept_path": "公司/二部/软件系统组"},
            {"id": 4, "name": "独立测试部", "dept_code": "", "dept_path": "公司/独立测试部"},
        ]
        # 未指定时严禁回落 dept_list[0]
        self.assertIsNone(import_archinfo.resolve_default_department_id(depts, ""))
        # dept_code 精确命中
        self.assertEqual(import_archinfo.resolve_default_department_id(depts, "D301"), 3)
        # dept_path 精确命中
        self.assertEqual(import_archinfo.resolve_default_department_id(depts, "公司/一部/软件系统组"), 2)
        # 唯一 name 命中
        self.assertEqual(import_archinfo.resolve_default_department_id(depts, "独立测试部"), 4)
        # 同名歧义抛错
        with self.assertRaises(ValueError):
            import_archinfo.resolve_default_department_id(depts, "软件系统组")
        # 不存在抛错
        with self.assertRaises(ValueError):
            import_archinfo.resolve_default_department_id(depts, "未知部门")


if __name__ == "__main__":
    unittest.main()
