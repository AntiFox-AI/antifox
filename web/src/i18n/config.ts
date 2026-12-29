import i18n from "i18next";
import { initReactI18next } from "react-i18next";

import zhCN from "./locales/zh-CN.json";

// 支持的语言。label 用各自母语名（永不翻译），供语言切换器展示。
// 新增一种语言 = 这里加一项 + 加一个 loader（见下）+ 一份 locale JSON，无需改任何页面。
export const LANGS = [
  { code: "zh-CN", label: "简体中文" },
  { code: "zh-TW", label: "繁體中文" },
  { code: "en-US", label: "English" },
  { code: "ja-JP", label: "日本語" },
  { code: "ko-KR", label: "한국어" },
  { code: "pt-BR", label: "Português" },
] as const;

export type LangCode = (typeof LANGS)[number]["code"];

export const DEFAULT_LANG: LangCode = "zh-CN";
export const LANG_STORAGE_KEY = "antifox-lang";

export function isLangCode(v: string | null | undefined): v is LangCode {
  return !!v && LANGS.some((l) => l.code === v);
}

// 默认语言（zh-CN）随主包静态加载——首帧预渲染一致、无闪烁、无 Suspense。
// 其余语言按需 import()：webpack 切成独立 chunk，用户切到该语言时才拉取，
// 故语言数量增长【不会】撑大所有用户的首屏包。
const loaders: Partial<Record<LangCode, () => Promise<{ default: Record<string, unknown> }>>> = {
  "zh-TW": () => import("./locales/zh-TW.json"),
  "en-US": () => import("./locales/en-US.json"),
  "ja-JP": () => import("./locales/ja-JP.json"),
  "ko-KR": () => import("./locales/ko-KR.json"),
  "pt-BR": () => import("./locales/pt-BR.json"),
};

const loaded = new Set<LangCode>([DEFAULT_LANG]);

// ensureLang 确保某语言资源已就绪（默认语言始终在包里；其余首次切换时懒加载）。
// 幂等：重复调用只加载一次。调用方应在 changeLanguage 之前 await 它。
export async function ensureLang(code: LangCode): Promise<void> {
  if (loaded.has(code)) return;
  const load = loaders[code];
  if (!load) return;
  const mod = await load();
  i18n.addResourceBundle(code, "translation", mod.default, true, true);
  loaded.add(code);
}

// 资源仅内置默认语言；非默认语言经 ensureLang 懒加载后注入。
if (!i18n.isInitialized) {
  void i18n.use(initReactI18next).init({
    resources: {
      "zh-CN": { translation: zhCN },
    },
    lng: DEFAULT_LANG,
    fallbackLng: DEFAULT_LANG,
    interpolation: { escapeValue: false },
    returnNull: false,
  });
}

export default i18n;
