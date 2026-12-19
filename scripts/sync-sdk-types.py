#!/usr/bin/env python3
"""Generate public-surface SDK type stubs for sdk-guidance/references/.

Sources (sibling SDK checkouts under repo root):
  - threadify-sdk/index.d.ts + browser.d.ts -> references/types-typescript.d.ts
  - threadify-sdk-python/threadify/*.py     -> references/types-python.pyi
  - threadify-sdk-go/*.go (via go doc)      -> references/types-go.txt

Usage:
  scripts/sync-sdk-types.py [--check]
"""

from __future__ import annotations

import ast
import builtins as py_builtins
import json
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DST_DIR = ROOT / "threadify-go" / "skills" / "sdk-guidance" / "references"

# Wire-only TS interfaces not referenced by any public SDK method signature.
TS_EXCLUDED_INTERFACES = {"ArchivedThreadData", "NotificationData"}

# Internal/wire-only Python symbols or constructors callers do not invoke directly.
PY_EXCLUDED_SYMBOLS = {"NotificationData"}
PY_HIDE_INIT_CLASSES = {
    "ThreadifyFactory",
    "Connection",
    "ThreadInstance",
    "StepContext",
    "SubStepContext",
    "Notification",
    "DataRetriever",
    "ArchivedThread",
    "ArchivedStep",
    "PermissionGrant",
    "WaitResult",
    "TriggeredStepContext",
    "TriggeredStepDefinition",
}

# Explicit public vs excluded partition for threadify-sdk-go top-level symbols.
# Any new exported Go symbol must be classified into one of these two sets.
GO_PUBLIC_SYMBOLS = {
    "ErrJobLeaseLost",
    "Version",
    "IsDuplicateError",
    "IsNonRetryableError",
    "NonRetryable",
    "RunStep",
    "RunStepAs",
    "StepAs",
    "AccessLevel",
    "ArchivedStep",
    "ArchivedThread",
    "CanOptions",
    "CheckpointOptions",
    "CompleteDataOptions",
    "ConnectOptions",
    "Connection",
    "DataRetriever",
    "HistoryQueryOptions",
    "InviteOptions",
    "InviteResponse",
    "JobRunMeta",
    "JobSnapshotStep",
    "JobThreadSnapshot",
    "JobTriggerInfo",
    "JoinOption",
    "Logger",
    "NonRetryableError",
    "Notification",
    "NotificationHandler",
    "Option",
    "PermissionGrant",
    "ProfileDataEntityMeta",
    "ProfileDataMeta",
    "ProfileDataOptions",
    "ProfileDataResponse",
    "ProfileEntitiesOptions",
    "ProfileEntitiesResponse",
    "ProfileEntityExportItem",
    "ProfileSectionData",
    "ProfileSectionResponse",
    "RefQuery",
    "ReportOptions",
    "Step",
    "StepContext",
    "StepReportError",
    "StepResult",
    "StepRetryOptions",
    "StepStatus",
    "SubStepData",
    "ThreadEndResponse",
    "ThreadInstance",
    "ThreadOptions",
    "TriggeredStep",
    "TriggeredStepContext",
    "ValidationDetail",
    "ValidationResult",
    "ValidationSeverity",
    "WaitForOptions",
    "WaitOptions",
    "WaitResult",
}

GO_EXCLUDED_SYMBOLS = {
    "ArchivedStepData",
    "ArchivedThreadData",
    "NotificationData",
    "StepHistoryData",
    "Config",
    "Factory",
    "GraphQLClient",
    "RequestError",
    "StartOption",
    "DefaultCloseTimeout",
}
GO_EXCLUDED_PREFIXES = ("Action", "Field", "Code")


def _strip_ts_excluded_interfaces(text: str) -> str:
    lines = text.splitlines()
    out: list[str] = []
    i = 0
    while i < len(lines):
        m = re.match(r"^export interface (\w+)\b", lines[i])
        if m and m.group(1) in TS_EXCLUDED_INTERFACES:
            # Also drop an immediately preceding single-line JSDoc comment if present.
            if out and out[-1].lstrip().startswith("/**") and out[-1].rstrip().endswith("*/"):
                out.pop()
            depth = lines[i].count("{") - lines[i].count("}")
            i += 1
            while i < len(lines) and depth > 0:
                depth += lines[i].count("{") - lines[i].count("}")
                i += 1
            while i < len(lines) and lines[i].strip() == "":
                i += 1
            continue
        out.append(lines[i])
        i += 1
    return "\n".join(out).strip()


def generate_typescript() -> str:
    sdk_dir = ROOT / "threadify-sdk"
    pkg = json.loads((sdk_dir / "package.json").read_text(encoding="utf-8"))
    version = pkg.get("version", "unknown")

    index_dts = _strip_ts_excluded_interfaces(
        (sdk_dir / "index.d.ts").read_text(encoding="utf-8")
    )
    browser_lines = []
    for line in (sdk_dir / "browser.d.ts").read_text(encoding="utf-8").splitlines():
        if line.startswith(("export { ", "export type { ", "import type { ")) and "./index.js" in line:
            continue
        browser_lines.append(line)
    browser_dts = "\n".join(browser_lines).strip()
    return (
        f"// Generated from @threadify/sdk v{version} (threadify-sdk/index.d.ts + browser.d.ts) by scripts/sync-sdk-types.sh.\n"
        f"// Public surface only. Do not edit by hand.\n\n"
        f"// === @threadify/sdk ===\n\n"
        f"{index_dts}\n\n"
        f"// === @threadify/sdk/browser ===\n\n"
        f"{browser_dts}\n"
    )


def _docstring_first_line(node: ast.AST) -> str | None:
    doc = ast.get_docstring(node, clean=True)
    if not doc:
        return None
    first = doc.splitlines()[0].strip()
    return first or None


def _stub_args(args: ast.arguments) -> str:
    """Render Python arguments with PEP 484 `= ...` defaults so internal constants aren't leaked."""
    clone = ast.arguments(
        posonlyargs=args.posonlyargs,
        args=args.args,
        vararg=args.vararg,
        kwonlyargs=args.kwonlyargs,
        kw_defaults=[ast.Constant(value=...) if d is not None else None for d in args.kw_defaults],
        kwarg=args.kwarg,
        defaults=[ast.Constant(value=...) for _ in args.defaults],
    )
    return ast.unparse(clone)


def _format_func_stub(node: ast.FunctionDef | ast.AsyncFunctionDef, indent: str) -> list[str]:
    lines: list[str] = []
    for dec in node.decorator_list:
        dec_src = ast.unparse(dec)
        if dec_src in {"classmethod", "staticmethod", "property", "overload"}:
            lines.append(f"{indent}@{dec_src}")
    prefix = "async def" if isinstance(node, ast.AsyncFunctionDef) else "def"
    args_src = _stub_args(node.args)
    ret_src = f" -> {ast.unparse(node.returns)}" if node.returns is not None else ""
    doc = _docstring_first_line(node)
    if doc:
        lines.append(f"{indent}{prefix} {node.name}({args_src}){ret_src}:")
        lines.append(f'{indent}    """{doc}"""')
        lines.append(f"{indent}    ...")
    else:
        lines.append(f"{indent}{prefix} {node.name}({args_src}){ret_src}: ...")
    return lines


def _format_class_stub(node: ast.ClassDef) -> list[str]:
    lines: list[str] = []
    for dec in node.decorator_list:
        dec_src = ast.unparse(dec)
        if "dataclass" in dec_src:
            lines.append(f"@{dec_src}")
    bases = [ast.unparse(b) for b in node.bases]
    for kw in node.keywords:
        bases.append(f"{kw.arg}={ast.unparse(kw.value)}")
    header = f"class {node.name}({', '.join(bases)}):" if bases else f"class {node.name}:"
    lines.append(header)

    body_lines: list[str] = []
    doc = _docstring_first_line(node)
    if doc:
        body_lines.append(f'    """{doc}"""')

    for item in node.body:
        if isinstance(item, ast.AnnAssign) and isinstance(item.target, ast.Name):
            if item.target.id.startswith("_"):
                continue
            ann = ast.unparse(item.annotation)
            if item.value is not None:
                body_lines.append(f"    {item.target.id}: {ann} = ...")
            else:
                body_lines.append(f"    {item.target.id}: {ann}")
        elif isinstance(item, ast.Assign):
            for tgt in item.targets:
                if isinstance(tgt, ast.Name) and not tgt.id.startswith("_"):
                    if isinstance(item.value, ast.Constant):
                        body_lines.append(f"    {tgt.id} = {ast.unparse(item.value)}")
                    else:
                        body_lines.append(f"    {tgt.id}: Any = ...")
        elif isinstance(item, (ast.FunctionDef, ast.AsyncFunctionDef)):
            if item.name == "__init__" and node.name in PY_HIDE_INIT_CLASSES:
                continue
            if item.name.startswith("_") and item.name not in {"__init__", "__aenter__", "__aexit__"}:
                continue
            body_lines.extend(_format_func_stub(item, "    "))

    if not body_lines:
        body_lines.append("    ...")
    lines.extend(body_lines)
    return lines


def _validate_python_stub(src: str) -> None:
    tree = ast.parse(src)
    defined: set[str] = set()
    for node in tree.body:
        if isinstance(node, (ast.ClassDef, ast.FunctionDef, ast.AsyncFunctionDef)):
            defined.add(node.name)
        elif isinstance(node, ast.Import):
            for a in node.names:
                defined.add(a.asname or a.name.split(".")[0])
        elif isinstance(node, ast.ImportFrom):
            for a in node.names:
                defined.add(a.asname or a.name)
        elif isinstance(node, ast.Assign):
            for t in node.targets:
                if isinstance(t, ast.Name):
                    defined.add(t.id)
        elif isinstance(node, ast.AnnAssign) and isinstance(node.target, ast.Name):
            defined.add(node.target.id)
    known = defined | set(dir(py_builtins)) | {"None", "True", "False", "Ellipsis"}
    refs = {
        n.id
        for n in ast.walk(tree)
        if isinstance(n, ast.Name) and isinstance(n.ctx, ast.Load)
    }
    undefined = sorted(refs - known)
    if undefined:
        raise ValueError(f"Generated types-python.pyi references undefined symbols: {', '.join(undefined)}")


def generate_python() -> str:
    pkg_dir = ROOT / "threadify-sdk-python" / "threadify"
    init_tree = ast.parse((pkg_dir / "__init__.py").read_text(encoding="utf-8"))

    exports: list[tuple[str, str]] = []
    version = "unknown"
    for node in init_tree.body:
        if isinstance(node, ast.ImportFrom) and node.module and node.module.startswith("threadify."):
            mod_name = node.module.split(".", 1)[1]
            for alias in node.names:
                if alias.name not in PY_EXCLUDED_SYMBOLS:
                    exports.append((mod_name, alias.name))
        elif isinstance(node, ast.Assign):
            for tgt in node.targets:
                if isinstance(tgt, ast.Name) and tgt.id == "__version__" and isinstance(node.value, ast.Constant):
                    version = str(node.value.value)

    module_defs: dict[str, dict[str, ast.AST]] = {}
    for mod_name, _ in exports:
        if mod_name in module_defs:
            continue
        mod_path = pkg_dir / f"{mod_name}.py"
        tree = ast.parse(mod_path.read_text(encoding="utf-8"))
        defs: dict[str, ast.AST] = {}
        for item in tree.body:
            if isinstance(item, (ast.ClassDef, ast.FunctionDef, ast.AsyncFunctionDef)):
                defs[item.name] = item
            elif isinstance(item, ast.AnnAssign) and isinstance(item.target, ast.Name):
                defs[item.target.id] = item
            elif isinstance(item, ast.Assign):
                for tgt in item.targets:
                    if isinstance(tgt, ast.Name):
                        defs[tgt.id] = item
        module_defs[mod_name] = defs

    out: list[str] = [
        f"# Generated from threadify-sdk v{version} (threadify-sdk-python/threadify/) by scripts/sync-sdk-types.sh.",
        "# Public surface only. Do not edit by hand.",
        "from __future__ import annotations",
        "import logging",
        "from collections.abc import AsyncIterator, Awaitable, Callable, Mapping, Sequence",
        "from contextlib import AbstractAsyncContextManager",
        "from dataclasses import dataclass",
        "from datetime import timedelta",
        "from enum import Enum",
        "from typing import Any, Literal, TypedDict",
        "",
        f'__version__: str  # "{version}"',
        "NotificationHandler = Callable[[Notification], Awaitable[None] | None]",
        "",
    ]

    for mod_name, symbol in exports:
        node = module_defs.get(mod_name, {}).get(symbol)
        if node is None:
            continue
        if isinstance(node, ast.ClassDef):
            out.extend(_format_class_stub(node))
            out.append("")
        elif isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
            out.extend(_format_func_stub(node, ""))
            out.append("")
        elif isinstance(node, ast.AnnAssign):
            out.append(ast.unparse(node))
            out.append("")
        elif isinstance(node, ast.Assign):
            out.append(ast.unparse(node))
            out.append("")

    rendered = "\n".join(out).rstrip() + "\n"
    _validate_python_stub(rendered)
    return rendered


def _is_go_excluded(name: str) -> bool:
    return name in GO_EXCLUDED_SYMBOLS or name.startswith(GO_EXCLUDED_PREFIXES)


def _discover_go_top_level_symbols(sdk_dir: Path) -> list[str]:
    proc = subprocess.run(
        ["go", "doc", "-short", "."],
        cwd=sdk_dir,
        capture_output=True,
        text=True,
        check=True,
    )
    symbols: list[str] = []
    for line in proc.stdout.splitlines():
        m = re.match(r"^(?:const|var|func|type)\s+([A-Z]\w*)\b", line)
        if m:
            symbols.append(m.group(1))
    return symbols


def _split_go_doc_blocks(doc_text: str) -> list[tuple[str, str, str]]:
    """Split `go doc -all` output into (section, symbol_name, block_text) tuples."""
    section = ""
    blocks: list[tuple[str, str, list[str]]] = []
    current: tuple[str, str, list[str]] | None = None

    for line in doc_text.splitlines():
        if line in {"CONSTANTS", "VARIABLES", "FUNCTIONS", "TYPES"}:
            if current is not None:
                blocks.append(current)
                current = None
            section = line
            continue
        if section == "":
            continue

        top_match: re.Match[str] | None = None
        if section == "VARIABLES":
            top_match = re.match(r"^var\s+([A-Z]\w*)\b", line)
        elif section == "FUNCTIONS":
            top_match = re.match(r"^func\s+([A-Z]\w*)\b", line)
        elif section == "TYPES":
            top_match = re.match(r"^type\s+([A-Z]\w*)\b", line)

        if top_match is not None:
            if current is not None:
                blocks.append(current)
            current = (section, top_match.group(1), [line])
        elif current is not None:
            current[2].append(line)

    if current is not None:
        blocks.append(current)
    return [(sec, sym, "\n".join(lines).strip()) for sec, sym, lines in blocks]


def generate_go() -> str:
    sdk_dir = ROOT / "threadify-sdk-go"
    version = (sdk_dir / "VERSION").read_text(encoding="utf-8").strip()

    exported = _discover_go_top_level_symbols(sdk_dir)
    unclassified = sorted(
        sym for sym in exported if sym not in GO_PUBLIC_SYMBOLS and not _is_go_excluded(sym)
    )
    if unclassified:
        raise ValueError(
            "Unclassified exported Go SDK symbol(s) in threadify-sdk-go: "
            + ", ".join(unclassified)
            + ". Add each to GO_PUBLIC_SYMBOLS or GO_EXCLUDED_SYMBOLS in scripts/sync-sdk-types.py."
        )

    proc = subprocess.run(
        ["go", "doc", "-all", "."],
        cwd=sdk_dir,
        capture_output=True,
        text=True,
        check=True,
    )
    blocks = _split_go_doc_blocks(proc.stdout)

    out: list[str] = [
        f"// Generated from github.com/ThreadifyDev/go-sdk v{version} by scripts/sync-sdk-types.sh.",
        "// Public surface only. Do not edit by hand.",
        "",
        'package threadify // import "github.com/ThreadifyDev/go-sdk"',
        "",
    ]
    emitted_section = ""
    for section, sym, text in blocks:
        if sym not in GO_PUBLIC_SYMBOLS:
            continue
        if section != emitted_section:
            out.append(section)
            out.append("")
            emitted_section = section
        out.append(text)
        out.append("")

    return "\n".join(out).rstrip() + "\n"


def main() -> int:
    check_mode = "--check" in sys.argv[1:]
    if len(sys.argv) > 2 or (len(sys.argv) == 2 and not check_mode):
        print("Usage: scripts/sync-sdk-types.py [--check]", file=sys.stderr)
        return 2

    missing = [
        name for name in ("threadify-sdk", "threadify-sdk-python", "threadify-sdk-go")
        if not (ROOT / name).is_dir()
    ]
    if missing:
        print(f"Missing sibling SDK directories: {', '.join(missing)}", file=sys.stderr)
        return 1

    outputs = {
        DST_DIR / "types-typescript.d.ts": generate_typescript(),
        DST_DIR / "types-python.pyi": generate_python(),
        DST_DIR / "types-go.txt": generate_go(),
    }

    if check_mode:
        drifted: list[str] = []
        for path, expected in outputs.items():
            actual = path.read_text(encoding="utf-8") if path.exists() else None
            if actual != expected:
                drifted.append(str(path.relative_to(ROOT)))
        if drifted:
            print(
                "SDK type stubs are out of sync:\n  "
                + "\n  ".join(drifted)
                + "\nRun `make sync-sdk-types` to update them.",
                file=sys.stderr,
            )
            return 1
        print("SDK type stubs are up to date.")
        return 0

    DST_DIR.mkdir(parents=True, exist_ok=True)
    for path, content in outputs.items():
        path.write_text(content, encoding="utf-8")
        print(f"Wrote {path.relative_to(ROOT)} ({len(content)} bytes)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
