import type { TFunction } from "i18next";

// Hashes of the six bundled editable prompt bodies, not runtime-rendered prompts.
const DEFAULT_PROMPT_HASHES: Record<string, string> = {
  goals: "9c51639015a0a648d08b52d0fa46b32eb432bd0eb4231d75b0ed5bf76ee235ca",
  planner: "3eece45974a576820681d5f431f307c808d3edaac1af0a6335aaf4ca93fdc9f4",
  mainagent: "eeb172b49e561334c68814ebfcd24f7eeb3fe5cf2d92f00e20bc802b0d477c73",
  worker: "97f1070ca554e17779f24672ed5d93bd3a9ffd2e815a6160158e81bb2ac1da9b",
  auto: "b2a71b82243607337b19f0642317fed88c144d536412d80eaaf90807f2905a1d",
  pentest: "eaf1e73f415493b6a21c33bff7131af0df1ee2c855fbd072c183504caab56b42",
};

const DEFAULT_WRAPUP_HASHES: Record<string, string> = {
  goals: "9d0b47458ae54a85cad722d7078eacbe40a11e40e6e7aef774bd8610a61a08b1",
  planner: "0afba34ad25d8dfe87bac7596dcaeb59040049ce5c412bd62c04f5881ad5dcce",
  mainagent: "52333c82468d757ce3818c8c88379f9d1e7488d9bc388d116abc3423fe9529fa",
  worker: "2613bf7d5d9fdc2f549667355eb747d92f53de2be3756a57361732aed8fd7ebe",
  auto: "9d0b47458ae54a85cad722d7078eacbe40a11e40e6e7aef774bd8610a61a08b1",
  pentest: "9d0b47458ae54a85cad722d7078eacbe40a11e40e6e7aef774bd8610a61a08b1",
};

async function contentHash(content: string): Promise<string | null> {
  if (!content || !globalThis.crypto?.subtle) return null;
  const normalized = content.replace(/^\uFEFF/, "").replace(/\r\n/g, "\n");
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(normalized));
  return Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

export async function agentPromptGuide(key: string, prompt: string, t: TFunction): Promise<string | null> {
  const expected = DEFAULT_PROMPT_HASHES[key];
  if (!expected) return null;
  const actual = await contentHash(prompt);
  return actual === expected ? t(`agentContentGuides.${key}.prompt`, { defaultValue: "" }) || null : null;
}

export async function agentWrapupGuide(key: string, saved: string, defaultValue: string, t: TFunction): Promise<string | null> {
  const expected = DEFAULT_WRAPUP_HASHES[key];
  if (!expected || (saved.trim() && saved !== defaultValue)) return null;
  return await contentHash(defaultValue) === expected
    ? t(`agentContentGuides.${key}.wrapup`, { defaultValue: "" }) || null
    : null;
}
