import type { TFunction } from "i18next";
import type { ReportTemplate, AuditLog, RBACUser } from "@/lib/types";

export function userDisplayName(user: RBACUser, t: TFunction): string {
  return user.is_builtin && user.username === "admin" && user.display_name === "管理员" // i18n-allow: exact seeded admin value
    ? t("systemDisplay.adminName") : user.display_name;
}

export function promptVersionNote(note: string, t: TFunction): string {
  if (note === "内置默认") return t("systemDisplay.builtinDefault"); // i18n-allow: stored system note
  if (note === "恢复为内置默认") return t("systemDisplay.restoredDefault"); // i18n-allow
  return note;
}

export function reportTemplateDisplay(template: ReportTemplate, t: TFunction) {
  const isDemo = template.name === "标准中文交付（示例）" // i18n-allow: exact seeded demo
    && template.company_name === "示例安全服务团队" // i18n-allow
    && template.locale === "zh-CN";
  return {
    name: isDemo ? t("systemDisplay.demoTemplateName") : template.name,
    company: isDemo ? t("systemDisplay.demoCompanyName") : template.company_name,
  };
}

export function auditMessageDisplay(log: AuditLog, t: TFunction): string {
  if (log.category !== "auth" || log.result !== "success") return log.message;
  if (log.action === "login" && log.message === "登录成功") return t("systemDisplay.loginSuccess"); // i18n-allow
  if (log.action === "init" && log.message === "首启初始化管理员密码") return t("systemDisplay.adminInitialized"); // i18n-allow
  return log.message;
}

export function resultSummaryDisplay(summary: string, t: TFunction): string {
  if (summary === "（运行被中断：任务暂停 / 终止 / 重启所致；未完成）") return t("systemDisplay.runInterrupted"); // i18n-allow
  const budget = /^（达运行预算上限，已收尾写回事实；本次无文字总结，终态: ([a-z_]+)）$/.exec(summary); // i18n-allow
  if (budget) return t("systemDisplay.budgetSummary", { reason: budget[1] });
  const empty = /^（无总结，终态: ([a-z_]+)）$/.exec(summary); // i18n-allow
  return empty ? t("systemDisplay.noSummary", { reason: empty[1] }) : summary;
}
