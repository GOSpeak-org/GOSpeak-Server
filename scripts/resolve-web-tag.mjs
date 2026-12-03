#!/usr/bin/env node
// 从本仓 server.yaml 声明版本派生 client web release tag。
// 四端统一版本：server 与 client/web 版本一致，web tag = gospeak-web-v<version>。
// 单一事实源：.github/versions/server.yaml；独立脚本避免 workflow 内联解析的引号转义问题。
import { readFileSync } from "node:fs";

const root = process.argv[2] ?? ".";
const src = readFileSync(`${root}/.github/versions/server.yaml`, "utf8");
const m = src.match(/^version:\s*["']?([^\s#"']+)["']?\s*(?:#.*)?$/m);
if (!m) throw new Error("missing version in .github/versions/server.yaml");
console.log(`gospeak-web-v${m[1]}`);
