import type { TFunction } from "i18next";
import type { SkillItem } from "@/lib/types";

// Front matter descriptions in the bundled Skills. The UI never rewrites their files.
const BUNDLED_DESCRIPTIONS: Record<string, string> = {
  "api-recon": "收集网站API接口时调用该skill。", // i18n-allow: exact source-data match
  "api-security-testing": "API安全测试的专业技能和方法论", // i18n-allow: exact source-data match
  "business-logic-testing": "业务逻辑漏洞测试的专业技能和方法论", // i18n-allow: exact source-data match
  "cloud-security-audit": "云安全审计的专业技能和方法论", // i18n-allow: exact source-data match
  "command-injection-testing": "命令注入漏洞测试的专业技能和方法论", // i18n-allow: exact source-data match
  "container-security-testing": "容器安全测试的专业技能和方法论", // i18n-allow: exact source-data match
  "csrf-testing": "CSRF跨站请求伪造测试的专业技能和方法论", // i18n-allow: exact source-data match
  "deserialization-testing": "反序列化漏洞测试的专业技能和方法论", // i18n-allow: exact source-data match
  "file-upload-testing": "文件上传漏洞测试的专业技能和方法论", // i18n-allow: exact source-data match
  "idor-testing": "IDOR不安全的直接对象引用测试的专业技能和方法论", // i18n-allow: exact source-data match
  "incident-response": "安全事件响应的专业技能和方法论", // i18n-allow: exact source-data match
  "ldap-injection-testing": "LDAP注入漏洞测试的专业技能和方法论", // i18n-allow: exact source-data match
  "mobile-app-security-testing": "移动应用安全测试的专业技能和方法论", // i18n-allow: exact source-data match
  "network-penetration-testing": "网络渗透测试的专业技能和方法论", // i18n-allow: exact source-data match
  "playwright-cli": "Automate browser interactions, test web pages and work with Playwright tests.", // i18n-allow: exact source-data match
  "report-generation": "渗透测试报告生成的可编辑内容——AI 改写 prompt 与固定骨架（方法论/测试清单/工具/参考规范/测试人员），按语言分文件。报告引擎每次生成读盘，编辑即时生效。", // i18n-allow: exact source-data match
  "scopesentry": "通过 ScopeSentry MCP 管理安全扫描平台（项目、任务、模板、资产、节点）。在用户提到 ScopeSentry、MCP、API Key、扫描任务、资产查询时使用。", // i18n-allow: exact source-data match
  "secure-code-review": "安全代码审查的专业技能和方法论", // i18n-allow: exact source-data match
  "security-automation": "安全自动化的专业技能和方法论", // i18n-allow: exact source-data match
  "security-awareness-training": "安全意识培训的专业技能和方法论", // i18n-allow: exact source-data match
  "sql-injection-testing": "SQL注入测试的专业技能和方法论", // i18n-allow: exact source-data match
  "ssrf-testing": "SSRF服务器端请求伪造测试的专业技能和方法论", // i18n-allow: exact source-data match
  "vulnerability-assessment": "漏洞评估的专业技能和方法论", // i18n-allow: exact source-data match
  "xpath-injection-testing": "XPath注入漏洞测试的专业技能和方法论", // i18n-allow: exact source-data match
  "xss-testing": "XSS跨站脚本攻击测试的专业技能", // i18n-allow: exact source-data match
  "xxe-testing": "XXE XML外部实体注入测试的专业技能和方法论", // i18n-allow: exact source-data match
};

/** Static purpose guide for a bundled Skill whose metadata still matches. */
export function skillPurposeGuide(skill: SkillItem, t: TFunction): string | null {
  if (skill.description !== BUNDLED_DESCRIPTIONS[skill.name]) return null;
  return t(`skillGuides.${skill.name}`, { defaultValue: skill.description });
}
