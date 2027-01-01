import type { TFunction } from "i18next";
import type { SkillItem } from "@/lib/types";

// SHA-256 of bundled Markdown after CRLF normalization. A changed file gets no default guide.
const BUNDLED_HASHES: Record<string, string> = {
  "api-recon/reference.md": "565b3e66fbf4800ef4fc1bc71e6784fee93f6c11a25e862a95636b328921658b",
  "api-recon/SKILL.md": "f49b3168635148a0168df8af9c99e5b2ce06aa5ef7c1714706b6e8eae3d63b61",
  "api-security-testing/SKILL.md": "9cdd1db1da39467561f324587c59cf22c27b2f1a3e5de3864b96de9084313ac6",
  "business-logic-testing/SKILL.md": "b45adaaa9f6f89e40f7093e0a324079d758c9088260d60a5fcd93f5b2727b6b4",
  "cloud-security-audit/SKILL.md": "4ff8c2ea092733b66885da2fef311e5703744f901e5f30dddf6e7d736d6cf63f",
  "command-injection-testing/SKILL.md": "3fd1d3145ceb5e8f28e86c29190a0101e21dbbc01bbbdda72e7143ee82c84c52",
  "container-security-testing/SKILL.md": "0089887074cbc8da11e5b6d7ba181de606bfe68196f151568e054f0b3f10eca6",
  "csrf-testing/SKILL.md": "790ea37df76ce7d66b614daa4b08ba1f125899ca6d3b9e40221f8d791296e5d1",
  "deserialization-testing/SKILL.md": "10ed6a406bddc0b12c71cdbab2beedcde359ef277b5dc3e90d4d7926ce0e2d9d",
  "file-upload-testing/SKILL.md": "e7c7d6fb5ed971c51fdf5a5fb79e80aa4996a48f6d205e84e1da24223ad15cd5",
  "idor-testing/SKILL.md": "0a591864467ba962c521977d3c3aa37447fd9da5b25a9361b91c006a7dce37ae",
  "incident-response/SKILL.md": "71534ce0482172451cbee4b466c43bdcd06d5c54a43745c3eebc2271ab4260ac",
  "ldap-injection-testing/SKILL.md": "da8745c158459fb4c7f0973ed3396ac1cedf47bc53186fb06944117c665cb458",
  "mobile-app-security-testing/SKILL.md": "21246c795b74193d95b13e5847044eb1b1fc8fae9144930c6204c99201fad884",
  "network-penetration-testing/SKILL.md": "8033e0b93685f6118d745ae17fe4b293418f2947dfefc805dda6da554ea7a0fc",
  "playwright-cli/references/element-attributes.md": "bf19aa4671e0a50a0fefa9c790f39124e803060eefe395042b723c29fcb7faa2",
  "playwright-cli/references/playwright-tests.md": "c5b0719fef2cfdff50bd744051b2f9afc119775db4b48e9b2882c1cf3886797c",
  "playwright-cli/references/request-mocking.md": "54e801c9663fc2b6d68ceb058cb1c360724c2499f42acc7852a68e83e5b5f37c",
  "playwright-cli/references/running-code.md": "d95c539a5990b71d02d8bdf1d9414df16191eb6cff95b0063820518b7a13dcb2",
  "playwright-cli/references/session-management.md": "cd3e261b8763bf952f1e371b876cb78d054379afec85482f9250633e1b7e6c44",
  "playwright-cli/references/storage-state.md": "9ac47f9ae4a1aedcd2077f8ac9ab1ba6bee1962cb83ff51adcd36fb6d83b5ec6",
  "playwright-cli/references/test-generation.md": "12f54cfa718d9e559bad918120a4ca4f11c933167713d1b9c5f99872eddaf749",
  "playwright-cli/references/tracing.md": "792e0ac7705e56ac48df84c0f5400221ce86107897c671590a64a4ea6a82508e",
  "playwright-cli/references/video-recording.md": "8555ab5400df0d90e66318aacc0a8a4418fbf872e7463824d55d5c41615abd83",
  "playwright-cli/SKILL.md": "29c0b669a524d42b51934d7db9144c1c07a566d0549ae6fb6ccd810e5a3cf61b",
  "report-generation/SKILL.md": "316942e6c3355fb2a134d21b8a6ad5c20463c7b1f2611fbb2dee737175430246",
  "scopesentry/SKILL.md": "7653202f58317264771c46c8dd3c81d67b3aa1e0f81a8fba33380de83e8e7026",
  "secure-code-review/SKILL.md": "3d6ee9ac396d93ba487e3d671c25afdd1d9683774c13fa039877e12f48efa144",
  "security-automation/SKILL.md": "0ffb9476c1461a98e72fcf9eca0db90c3cfb7cbe7f0efed8ddac3857799554a2",
  "security-awareness-training/SKILL.md": "65fe05d5912c7b96707a61e1900dd6ffd1ac2e1d487e47974aac91e91585247e",
  "sql-injection-testing/SKILL.md": "477d3fba2f796be18fb021874dd5290550dca584e691333b64779a87a1fcf3fc",
  "ssrf-testing/SKILL.md": "18accfef0f08ee1e22b919e7ed48ab1f4752c1d68e3e89cba6bd4293b7b30219",
  "vulnerability-assessment/SKILL.md": "7d0aacbd12e06dafece0703864ea6f23f3ba8a0e6bfcaece2680e941d3df3431",
  "xpath-injection-testing/SKILL.md": "7e5fb549876f4766fbc541df260d70b40e517c4c4b1835938bcd94813a4298b6",
  "xss-testing/SKILL.md": "5c4609c1743a9193b655f1f99e7b3beeba605f40ec38f8bc277cffdca44e3c1d",
  "xxe-testing/SKILL.md": "c564d17036e1c7a6791a60abdc36785b26eb962f1a2424196776466173d3c7a2",
};

export async function skillDocumentGuide(skill: SkillItem, path: string, content: string, t: TFunction): Promise<string | null> {
  const expected = BUNDLED_HASHES[`${skill.name}/${path}`];
  if (!expected || !content || !globalThis.crypto?.subtle) return null;
  const normalized = content.replace(/^\uFEFF/, "").replace(/\r\n/g, "\n");
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(normalized));
  const actual = Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, "0")).join("");
  if (actual !== expected) return null;
  if (path === "SKILL.md") return t(`skillDocumentGuides.${skill.name}`, { defaultValue: skill.description ?? skill.name });
  const key = path.replaceAll("/", ".").replaceAll("-", "_").replaceAll(".md", "");
  return t(`skillReferenceGuides.${skill.name}.${key}`, { defaultValue: "" }) || null;
}
