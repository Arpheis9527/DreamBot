#!/usr/bin/env python
# -*- coding: utf-8 -*-
"""编译 contracts/Squad.sol 并生成 Go 内嵌文件 squad_gen.go。

用法（在 dreambot/src 目录下）：
    python tools/gen_squad.py
"""
import json
import os
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SOLC = r"D:\funverse\work\solc\solc.exe"
SRC = os.path.join(ROOT, "contracts", "Squad.sol")
OUT = os.path.join(ROOT, "squad_gen.go")

SETTINGS = {
    "optimizer": {"enabled": True, "runs": 200},
    "evmVersion": "cancun",
    "metadata": {"bytecodeHash": "none", "appendCBOR": False},
    "outputSelection": {
        "*": {
            "*": [
                "abi",
                "evm.bytecode.object",
                "evm.deployedBytecode.object",
                "evm.deployedBytecode.immutableReferences",
            ],
            "": ["ast"],
        }
    },
}


def main():
    with open(SRC, "r", encoding="utf-8") as f:
        content = f.read()
    payload = {
        "language": "Solidity",
        "sources": {"Squad.sol": {"content": content}},
        "settings": SETTINGS,
    }
    proc = subprocess.run(
        [SOLC, "--standard-json"],
        input=json.dumps(payload).encode(),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if proc.returncode != 0:
        print(proc.stderr.decode("utf-8", "replace"))
        sys.exit(1)
    out = json.loads(proc.stdout.decode("utf-8"))
    errors = [e for e in out.get("errors", []) if e.get("severity") == "error"]
    if errors:
        for e in errors:
            print(e.get("formattedMessage", e.get("message")))
        sys.exit(1)

    contract = out["contracts"]["Squad.sol"]["Squad"]
    abi = contract["abi"]
    creation = "0x" + contract["evm"]["bytecode"]["object"]
    runtime = "0x" + contract["evm"]["deployedBytecode"]["object"]
    imm = contract["evm"]["deployedBytecode"].get("immutableReferences", {})

    # AST 里找到 immutable 变量名 -> AST id
    ast = out["sources"]["Squad.sol"]["ast"]
    id_to_name = {}

    def walk(node):
        if isinstance(node, dict):
            if node.get("nodeType") == "VariableDeclaration" and node.get("stateVariable"):
                if node.get("mutability") == "immutable" or node.get("constant") is not True:
                    name = node.get("name")
                    if name and node.get("mutability") == "immutable":
                        id_to_name[str(node.get("id"))] = name
            for v in node.values():
                walk(v)
        elif isinstance(node, list):
            for v in node:
                walk(v)

    walk(ast)
    immutables = {}
    for ast_id, refs in imm.items():
        name = id_to_name.get(str(ast_id))
        if not name:
            print("WARN: 找不到 immutable AST id", ast_id, file=sys.stderr)
            continue
        immutables[name] = sorted({int(r["start"]) for r in refs})

    # 生成 Go 文件
    def gostr(s):
        return json.dumps(s)

    lines = []
    lines.append("package main\n")
    lines.append("// 由 tools/gen_squad.py 自动生成，请勿手改。\n")
    lines.append("const squadABI = `" + json.dumps(abi, separators=(",", ":")) + "`\n")
    lines.append("const squadBytecode = " + gostr(creation) + "\n")
    lines.append("const squadRuntime = " + gostr(runtime) + "\n")
    lines.append("var squadImmutables = map[string][]int{")
    for name in sorted(immutables):
        offs = ", ".join(str(o) for o in immutables[name])
        lines.append('\t"%s": {%s},' % (name, offs))
    lines.append("}\n")

    with open(OUT, "w", encoding="utf-8", newline="\n") as f:
        f.write("\n".join(lines))

    print("squad_gen.go written")
    print("creation bytes:", (len(creation) - 2) // 2)
    print("runtime  bytes:", (len(runtime) - 2) // 2)
    print("immutables:", {k: len(v) for k, v in immutables.items()})


if __name__ == "__main__":
    main()
