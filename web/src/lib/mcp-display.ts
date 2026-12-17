import type { TFunction } from "i18next";
import type { MCPServer } from "@/lib/types";

const DEFAULT_DESCRIPTIONS: Record<string, string> = {
  filesystem: "读写本地文件系统——在渗透测试中存取载荷、脚本输出、发现的配置文件等", // i18n-allow: exact source-data match
  github: "GitHub 仓库侦察——搜索公开代码库中可能泄露的凭据、密钥、敏感配置，或分析目标组织开源项目代码（需在 MCP 页填入 GITHUB_PERSONAL_ACCESS_TOKEN 后启用）", // i18n-allow
};

export function mcpDisplayDescription(server: MCPServer, t: TFunction): string {
  const description = server.description ?? "";
  if (description !== DEFAULT_DESCRIPTIONS[server.name]) return description;
  return t(`builtinMcpDescriptions.${server.name}`, { defaultValue: description });
}
