import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { join } from 'node:path';
import { test } from 'node:test';
import assert from 'node:assert/strict';

const requireWeb = createRequire(new URL('../web/package.json', import.meta.url));
const ts = requireWeb('typescript');
const sourceRoot = new URL('../web/src/lib/', import.meta.url);
function load(name) {
  const source = readFileSync(new URL(name, sourceRoot), 'utf8');
  const { outputText } = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } });
  const exports = {};
  new Function('exports', outputText)(exports);
  return exports;
}
const { agentDisplayName, agentDisplayDescription } = load('agent-display.ts');
const { mcpDisplayDescription } = load('mcp-display.ts');
const { interceptRuleDisplayName } = load('intercept-display.ts');
const { auditMessageDisplay, reportTemplateDisplay, resultSummaryDisplay, promptVersionNote, userDisplayName } = load('system-display.ts');
const korean = JSON.parse(readFileSync(new URL('../web/src/i18n/locales/ko-KR.json', import.meta.url), 'utf8'));
const english = JSON.parse(readFileSync(new URL('../web/src/i18n/locales/en-US.json', import.meta.url), 'utf8'));
function translator(locale) {
  return (key, options = {}) => {
    const value = key.split('.').reduce((v, part) => v?.[part], locale) ?? options.defaultValue ?? key;
    return typeof value === 'string' ? value.replaceAll('{{reason}}', options.reason ?? '') : value;
  };
}
const ko = translator(korean), en = translator(english);

test('built-in agent names and descriptions follow locale while edits survive', () => {
  const agent = { key: 'goals', builtin: true, name: '目标拆解', description: '把渗透任务目标拆解成若干独立、可验证的子目标。' };
  assert.equal(agentDisplayName(agent, ko), '목표 분해');
  assert.equal(agentDisplayName(agent, en), 'Goal Decomposer');
  assert.equal(agentDisplayDescription(agent, ko), korean.builtinAgentDescriptions.goals);
  assert.equal(agentDisplayName({ ...agent, name: 'My Agent' }, ko), 'My Agent');
  assert.equal(agentDisplayDescription({ ...agent, description: 'My description' }, ko), 'My description');
  assert.equal(agentDisplayName({ ...agent, key: 'unknown' }, ko), agent.name);
  assert.equal(agentDisplayName({ ...agent, builtin: false }, ko), agent.name);
});

test('MCP and intercept display preserve unknown and edited values', () => {
  const mcp = { name: 'filesystem', description: '读写本地文件系统——在渗透测试中存取载荷、脚本输出、发现的配置文件等' };
  assert.equal(mcpDisplayDescription(mcp, ko), korean.builtinMcpDescriptions.filesystem);
  assert.equal(mcpDisplayDescription({ ...mcp, description: 'Custom' }, ko), 'Custom');
  assert.equal(interceptRuleDisplayName('[内置] 递归强制删除 rm -rf', ko), korean.builtinRuleNames.rule0);
  assert.equal(interceptRuleDisplayName('Custom rule', ko), 'Custom rule');
});

test('system display translates only exact seeded and known audit values', () => {
  const template = { name: '标准中文交付（示例）', company_name: '示例安全服务团队', locale: 'zh-CN' };
  assert.equal(reportTemplateDisplay(template, ko).name, korean.systemDisplay.demoTemplateName);
  assert.equal(reportTemplateDisplay({ ...template, company_name: 'Custom' }, ko).name, template.name);
  const audit = { category: 'auth', action: 'login', result: 'success', message: '登录成功' };
  assert.equal(auditMessageDisplay(audit, ko), korean.systemDisplay.loginSuccess);
  assert.equal(auditMessageDisplay({ ...audit, message: 'Other' }, ko), 'Other');
  assert.equal(promptVersionNote('内置默认', ko), korean.systemDisplay.builtinDefault);
  assert.equal(promptVersionNote('Custom', ko), 'Custom');
  assert.equal(userDisplayName({ username: 'admin', is_builtin: true, display_name: '管理员' }, ko), korean.systemDisplay.adminName);
  assert.equal(userDisplayName({ username: 'admin', is_builtin: true, display_name: 'My Admin' }, ko), 'My Admin');
  assert.equal(userDisplayName({ username: 'admin', is_builtin: false, display_name: '管理员' }, ko), '管理员');
  assert.equal(resultSummaryDisplay('（无总结，终态: timeout）', ko), '요약 없음. 종료 상태: timeout');
  assert.equal(resultSummaryDisplay('User summary', ko), 'User summary');
});
