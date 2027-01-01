import type { TFunction } from "i18next";

// Exact names from the built-in seed. Display only; rule storage and behavior stay unchanged.
const RULE_NAMES: Record<string, string> = {
  "[内置] 递归强制删除 rm -rf": "rule0", // i18n-allow: source-data match
  "[内置] 删除系统关键目录": "rule1", // i18n-allow: source-data match
  "[内置] 磁盘格式化 mkfs": "rule2", // i18n-allow: source-data match
  "[内置] 覆写磁盘设备 dd": "rule3", // i18n-allow: source-data match
  "[内置] Fork 炸弹": "rule4", // i18n-allow: source-data match
  "[内置] 关机 / 重启": "rule5", // i18n-allow: source-data match
  "[内置] 杀死全部进程": "rule6", // i18n-allow: source-data match
  "[内置] 磁盘擦除 shred / wipe": "rule7", // i18n-allow: source-data match
  "[内置] 清空防火墙规则": "rule8", // i18n-allow: source-data match
  "[内置] SQL DROP DATABASE / TABLE / SCHEMA": "rule9", // i18n-allow: source-data match
  "[内置] SQL TRUNCATE": "rule10", // i18n-allow: source-data match
  "[内置] MongoDB drop / dropDatabase": "rule11", // i18n-allow: source-data match
  "[内置] Redis FLUSHALL / FLUSHDB": "rule12", // i18n-allow: source-data match
  "[内置] curl / wget 发送 DELETE 请求": "rule13", // i18n-allow: source-data match
  "[内置] Python HTTP 客户端 DELETE（requests/httpx/aiohttp）": "rule14", // i18n-allow: source-data match
  "[内置] 脚本中声明 HTTP DELETE 方法（JS/通用）": "rule15", // i18n-allow: source-data match
  "[内置] 批量清空 / 清除接口路径": "rule16", // i18n-allow: source-data match
};

export function interceptRuleDisplayName(name: string, t: TFunction): string {
  const key = RULE_NAMES[name];
  return key ? t(`builtinRuleNames.${key}`, { defaultValue: name }) : name;
}
