#!/usr/bin/env node
// 校验：扫 src 下所有 t("key")/t('key') 引用，跟 zh-CN.json 对账。
// 报告：① 代码引用但 JSON 缺失的键（会显示原始 key，需补）；② 残留中文硬编码文件。
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const SRC = fileURLToPath(new URL("../web/src/", import.meta.url));
const zhCN = JSON.parse(readFileSync(join(SRC, "i18n/locales/zh-CN.json"), "utf8"));

function walk(dir, acc = []) {
  for (const e of readdirSync(dir)) {
    const p = join(dir, e);
    const s = statSync(p);
    if (s.isDirectory()) walk(p, acc);
    else if (/\.(tsx?|ts)$/.test(e)) acc.push(p);
  }
  return acc;
}

function hasKey(obj, dotted) {
  return dotted.split(".").reduce((o, k) => (o && typeof o === "object" ? o[k] : undefined), obj) !== undefined;
}

const files = walk(SRC);
const KEY_RE = /\bt\(\s*["'`]([a-zA-Z0-9_.]+)["'`]/g;
const missing = new Map(); // key -> [files]
let refCount = 0;

for (const f of files) {
  const src = readFileSync(f, "utf8");
  let m;
  while ((m = KEY_RE.exec(src))) {
    const key = m[1];
    if (!key.includes(".")) continue; // 跳过非命名空间键（如变量）
    refCount++;
    if (!hasKey(zhCN, key)) {
      const rel = f.replace(SRC, "").replaceAll("\\", "/");
      if (!missing.has(key)) missing.set(key, new Set());
      missing.get(key).add(rel);
    }
  }
}

console.log(`扫描 ${files.length} 文件，${refCount} 处 t() 引用。`);
if (missing.size === 0) {
  console.log("✓ 所有 t() 键在 zh-CN.json 中都存在。");
} else {
  console.log(`✗ ${missing.size} 个键在 zh-CN.json 缺失：`);
  for (const [k, fs] of missing) console.log(`  ${k}  ← ${[...fs].join(", ")}`);
}

// 残留中文（注释感知 + 白名单）。目标：只报"真·未抽取的 UI 中文"，
// 不报注释、不报后端字串匹配、不报刻意保留的母语标签。
const CJK = /[一-鿿]/;
// 整文件豁免：纯配置/数据文件——其中文要么经 key 渲染（nav 回退），
// 要么是刻意的母语标签（LANGS）/构建期静态页面元数据。
const IGNORE_FILES = [
  "navigation/sidebar/sidebar-items.ts", // nav title 为 t(`nav.${id}`,{defaultValue}) 的回退默认值
  "config/app-config.ts", // 静态 <title>/meta（构建期注入，非运行时可切语言）
  "i18n/config.ts", // LANGS 母语标签，永不翻译
];
// 行内豁免：行尾注释含 `i18n-allow` 的行跳过（用于匹配后端中文字串等非 UI 文本）。
const residual = [];
for (const f of files) {
  const rel = f.replace(SRC, "").replaceAll("\\", "/");
  if (rel.includes("i18n/locales/") || rel.includes("lib/mock/")) continue;
  if (IGNORE_FILES.some((s) => rel.endsWith(s))) continue;
  // 先去块注释 /* ... */，再逐行去行尾 // 注释，最后测中文。
  const noBlock = readFileSync(f, "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  let n = 0;
  for (const line of noBlock.split("\n")) {
    if (line.includes("i18n-allow")) continue;
    if (CJK.test(line.split("//")[0])) n++;
  }
  if (n > 0) residual.push([rel, n]);
}
residual.sort((a, b) => b[1] - a[1]);
console.log(`\n残留含中文（非注释、非 mock/locale、非白名单）文件 ${residual.length} 个：`);
for (const [f, n] of residual) console.log(`  ${String(n).padStart(4)}  ${f}`);

process.exit(missing.size === 0 && residual.length === 0 ? 0 : 1);
