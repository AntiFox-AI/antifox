#!/usr/bin/env node
// i18n 自动同步管线：以 zh-CN.json 为唯一事实源，把"缺失/为空"的 key 用 LLM 补齐到
// 目标 locale——【只填空，绝不覆盖已有翻译】（尊重社区 native 翻译）。输出按 zh-CN 的
// 结构与顺序重建（顺带剔除 zh-CN 已无的陈旧 key），故 locale 永不漂移。
//
// 用法：
//   node scripts/i18n-sync.mjs                  # 同步所有已存在的非 zh-CN locale
//   node scripts/i18n-sync.mjs ja-JP ko-KR      # 只同步指定（可用于新建语言）
//   node scripts/i18n-sync.mjs --dry            # 只报缺失数量，不调用 LLM
//
// 环境变量（OpenAI 兼容 chat 端点，与知识库 embedder 同款配置习惯）：
//   ANTIFOX_I18N_LLM_BASE   如 https://api.deepseek.com    （默认 https://api.openai.com）
//   ANTIFOX_I18N_LLM_KEY    API Key（必填，除非 --dry）
//   ANTIFOX_I18N_LLM_MODEL  如 deepseek-chat / gpt-4o-mini （默认 gpt-4o-mini）
import { readdirSync, readFileSync, writeFileSync } from "node:fs";

const LOCALE_DIR = new URL("../web/src/i18n/locales/", import.meta.url);
const SOURCE = "zh-CN";
const BATCH = 40;

const LANG_NAME = {
  "zh-TW": "Traditional Chinese (Taiwan, 台灣用語)",
  "en-US": "English",
  "ja-JP": "Japanese (日本語)",
  "ko-KR": "Korean (한국어)",
  "pt-BR": "Brazilian Portuguese (português do Brasil)",
};

const args = process.argv.slice(2);
const dry = args.includes("--dry");
const targets = args.filter((a) => !a.startsWith("--"));

const read = (code) => JSON.parse(readFileSync(new URL(`${code}.json`, LOCALE_DIR), "utf8"));
const exists = (code) =>
  readdirSync(LOCALE_DIR).includes(`${code}.json`);

// flatten/unflatten between nested ns objects and dotted keys.
function flatten(obj, prefix = "", out = {}) {
  for (const [k, v] of Object.entries(obj)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (v && typeof v === "object" && !Array.isArray(v)) flatten(v, key, out);
    else out[key] = v;
  }
  return out;
}
function setDotted(obj, dotted, val) {
  const parts = dotted.split(".");
  let o = obj;
  for (let i = 0; i < parts.length - 1; i++) {
    o[parts[i]] ??= {};
    o = o[parts[i]];
  }
  o[parts[parts.length - 1]] = val;
}
// Rebuild target in SOURCE's shape/order: existing target value wins; else filled map.
function rebuild(sourceFlat, targetFlat, filled) {
  const out = {};
  for (const key of Object.keys(sourceFlat)) {
    const cur = targetFlat[key];
    const val = cur !== undefined && cur !== "" ? cur : (filled[key] ?? cur ?? "");
    setDotted(out, key, val);
  }
  return out;
}

async function translateBatch(pairs, targetName, model, base, key) {
  const sys =
    `You are a professional UI localization engine for a cybersecurity product (an autonomous ` +
    `penetration-testing platform). Translate the VALUES from Simplified Chinese to ${targetName}. ` +
    `Rules: (1) return ONLY a JSON object mapping each input key to its translated string, keys ` +
    `byte-identical; (2) preserve i18next placeholders like {{name}} / {{status}} EXACTLY; ` +
    `(3) keep technical terms in English: Agent, MCP, CVE, Payload, Worker, Planner, token, SSE, ` +
    `RBAC, IDOR, XSS, SQL, JWT, API, nmap; (4) natural punctuation for the target language; ` +
    `(5) no explanations, no markdown fences.`;
  const user = JSON.stringify(Object.fromEntries(pairs));
  const res = await fetch(`${base.replace(/\/$/, "")}/v1/chat/completions`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${key}` },
    body: JSON.stringify({
      model,
      messages: [{ role: "system", content: sys }, { role: "user", content: user }],
      temperature: 0,
      response_format: { type: "json_object" },
    }),
  });
  if (!res.ok) throw new Error(`LLM ${res.status}: ${await res.text()}`);
  const data = await res.json();
  const content = data.choices?.[0]?.message?.content ?? "{}";
  return JSON.parse(content.replace(/^```json\n?|```$/g, "").trim());
}

async function syncOne(code, sourceFlat) {
  const target = exists(code) ? read(code) : {};
  const targetFlat = flatten(target);
  const missing = Object.keys(sourceFlat).filter(
    (k) => targetFlat[k] === undefined || targetFlat[k] === "",
  );
  console.log(`\n[${code}] 缺失/为空 ${missing.length} / ${Object.keys(sourceFlat).length} 键`);
  if (dry || missing.length === 0) {
    if (!dry && missing.length === 0) {
      // still rebuild to enforce order/parity even when nothing to fill
      writeFileSync(new URL(`${code}.json`, LOCALE_DIR), JSON.stringify(rebuild(sourceFlat, targetFlat, {}), null, 2) + "\n");
      console.log(`[${code}] 无需翻译，已按 zh-CN 结构规范化。`);
    }
    return;
  }
  const base = process.env.ANTIFOX_I18N_LLM_BASE || "https://api.openai.com";
  const key = process.env.ANTIFOX_I18N_LLM_KEY;
  const model = process.env.ANTIFOX_I18N_LLM_MODEL || "gpt-4o-mini";
  if (!key) {
    console.error("✗ 需要 ANTIFOX_I18N_LLM_KEY（或加 --dry 只看缺失）。");
    process.exit(2);
  }
  const name = LANG_NAME[code] || code;
  const filled = {};
  for (let i = 0; i < missing.length; i += BATCH) {
    const chunk = missing.slice(i, i + BATCH).map((k) => [k, sourceFlat[k]]);
    process.stdout.write(`  翻译 ${i + 1}–${i + chunk.length} …`);
    const got = await translateBatch(chunk, name, model, base, key);
    for (const [k] of chunk) if (typeof got[k] === "string") filled[k] = got[k];
    console.log(` ✓`);
  }
  const out = rebuild(sourceFlat, targetFlat, filled);
  writeFileSync(new URL(`${code}.json`, LOCALE_DIR), JSON.stringify(out, null, 2) + "\n");
  console.log(`[${code}] 已补 ${Object.keys(filled).length} 键并写回（保留既有翻译）。`);
}

const sourceFlat = flatten(read(SOURCE));
const list = targets.length
  ? targets
  : readdirSync(LOCALE_DIR)
      .filter((f) => f.endsWith(".json") && f !== `${SOURCE}.json`)
      .map((f) => f.replace(/\.json$/, ""));
console.log(`源 = ${SOURCE}（${Object.keys(sourceFlat).length} 键）；目标 = ${list.join(", ")}${dry ? "（dry-run）" : ""}`);
for (const code of list) await syncOne(code, sourceFlat);
