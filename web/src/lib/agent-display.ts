import type { TFunction } from "i18next";
import type { Agent } from "@/lib/types";

const BUILTIN_KEYS = new Set(["goals", "planner", "mainagent", "worker", "auto", "pentest"]);
const DEFAULT_NAMES: Record<string, string> = {
  goals: "目标拆解", // i18n-allow: exact source-data match
  planner: "规划", // i18n-allow
  mainagent: "主", // i18n-allow
  worker: "执行", // i18n-allow
  auto: "Auto",
  pentest: "渗透测试", // i18n-allow
};
const DEFAULT_DESCRIPTIONS: Record<string, string> = {
  goals: "把渗透任务目标拆解成若干独立、可验证的子目标。", // i18n-allow: exact source-data match
  planner: "读取态势、判定目标，只在确有未覆盖的新方向时补充探索意图（每任务一个规划循环）。", // i18n-allow
  mainagent: "人机接口：观察进展，把人的意图落成 hint 或高优先级意图。", // i18n-allow
  worker: "领取一条意图执行，把发现的事实/漏洞写回知识图谱后停止。", // i18n-allow
  auto: "平台操作助手：用工具管理任务(建/看/暂停/给提示)与资产，并可创建/修改 skill、自定义工具、MCP。", // i18n-allow
  pentest: "独立渗透 agent：一人从侦察→找攻击面→深入利用→验证→收尾走完整条链，自己规划、自己执行、自己对抗式验证。", // i18n-allow
};

/** Translate only known system agents; user-managed names remain untouched. */
export function agentDisplayName(agent: Agent, t: TFunction): string {
  if (!agent.builtin || !BUILTIN_KEYS.has(agent.key) || agent.name !== DEFAULT_NAMES[agent.key]) return agent.name;
  return t(`builtinAgents.${agent.key}`, { defaultValue: agent.name });
}

export function agentDisplayDescription(agent: Agent, t: TFunction): string {
  const description = agent.description ?? "";
  if (!agent.builtin || description !== DEFAULT_DESCRIPTIONS[agent.key]) return description;
  return t(`builtinAgentDescriptions.${agent.key}`, { defaultValue: description });
}

/** Generic role overview only when the whole built-in identity is unchanged. */
export function agentRoleGuide(agent: Agent, t: TFunction): string | null {
  if (!agent.builtin || !BUILTIN_KEYS.has(agent.key) || agent.name !== DEFAULT_NAMES[agent.key] || agent.description !== DEFAULT_DESCRIPTIONS[agent.key]) return null;
  return t(`builtinAgentDescriptions.${agent.key}`, { defaultValue: agent.description });
}
