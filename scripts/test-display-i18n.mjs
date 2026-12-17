import { readFileSync, readdirSync } from 'node:fs';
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
const { agentDisplayName, agentDisplayDescription, agentRoleGuide } = load('agent-display.ts');
const { mcpDisplayDescription } = load('mcp-display.ts');
const { interceptRuleDisplayName } = load('intercept-display.ts');
const { systemToolDisplayDescription, systemToolDisplayGuide } = load('system-tool-display.ts');
const { skillPurposeGuide } = load('skill-display.ts');
const { skillDocumentGuide } = load('skill-document-display.ts');
const { agentPromptGuide, agentWrapupGuide } = load('agent-content-display.ts');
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

test('system tool cards and scope share display guides without changing source values', () => {
  const tool = { key: 'traffic_get', system: true, description: '按 id 取一条已抓流量的请求/响应原文（过大会截断）。配合 traffic_search 用，避免重复 curl。' };
  const original = structuredClone(tool);
  assert.equal(systemToolDisplayDescription(tool, ko), korean.systemToolDetails.traffic_get.split('.')[0]);
  assert.equal(systemToolDisplayGuide(tool, ko), korean.systemToolDetails.traffic_get);
  assert.equal(systemToolDisplayDescription(tool, en), english.systemToolGuides.traffic);
  assert.deepEqual(tool, original);
  assert.equal(systemToolDisplayDescription({ ...tool, description: 'My description' }, ko), 'My description');
  assert.equal(systemToolDisplayGuide({ ...tool, description: 'My description' }, ko), null);
  assert.equal(systemToolDisplayDescription({ ...tool, key: 'unknown' }, ko), tool.description);
  assert.equal(systemToolDisplayDescription({ ...tool, system: false }, ko), tool.description);
  const taskTool = { key: 'list_tasks', system: true, description: '列出所有任务(id/描述/目标/状态/运行时长/父任务/LLM 配置)，编排 agent 用它掌握全局、看哪些任务卡太久、各自用哪个 LLM。运行时长：运行中=创建→现在，终态=创建→最后活动(秒)。llm_profile：任务 planner/worker 用的配置名，(激活配置)=跟随全局激活。' };
  assert.equal(systemToolDisplayDescription(taskTool, ko), korean.systemToolDetails.list_tasks.split('.')[0]);
  assert.equal(systemToolDisplayDescription(taskTool, en), english.systemToolGuides.inspect);
  const profilesTool = { key: 'list_llm_profiles', system: true, description: '列出可用的 LLM 配置(profile)：id、名称、模型、格式、是否为当前激活配置。用 id 给 spawn_task 的 llm_profile_id 参数指定子任务专属 LLM（如侦察用便宜模型、利用用强模型）。不含 API Key。' };
  assert.equal(systemToolDisplayDescription(profilesTool, ko), korean.systemToolDetails.list_llm_profiles.split('.')[0]);
});

test('bundled Markdown guides follow exact document bytes and file path', async () => {
  const skill = { name: 'api-recon', description: 'custom metadata', files: ['SKILL.md', 'reference.md'] };
  const root = readFileSync(new URL('../skills/api-recon/SKILL.md', import.meta.url), 'utf8');
  const reference = readFileSync(new URL('../skills/api-recon/reference.md', import.meta.url), 'utf8');
  assert.equal(await skillDocumentGuide(skill, 'SKILL.md', root, ko), korean.skillDocumentGuides['api-recon']);
  assert.equal(await skillDocumentGuide(skill, 'reference.md', reference, ko), korean.skillReferenceGuides['api-recon'].reference);
  assert.equal(await skillDocumentGuide(skill, 'reference.md', reference + '\ncustom', ko), null);
  assert.equal(await skillDocumentGuide(skill, 'other.md', reference, ko), null);
  const business = { name: 'business-logic-testing', description: '', files: ['SKILL.md'] };
  const content = readFileSync(new URL('../skills/business-logic-testing/SKILL.md', import.meta.url), 'utf8');
  assert.equal(await skillDocumentGuide(business, 'SKILL.md', content, ko), korean.skillDocumentGuides['business-logic-testing']);
  let checked = 0;
  for (const skillName of readdirSync(new URL('../skills/', import.meta.url))) {
    const walk = (dir, prefix = '') => readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
      const path = `${prefix}${entry.name}`;
      return entry.isDirectory() ? walk(new URL(`${entry.name}/`, dir), `${path}/`) : path.endsWith('.md') ? [path] : [];
    });
    for (const path of walk(new URL(`../skills/${skillName}/`, import.meta.url))) {
      const body = readFileSync(new URL(`../skills/${skillName}/${path}`, import.meta.url), 'utf8');
      const guide = await skillDocumentGuide({ name: skillName, files: [path] }, path, body, ko);
      assert.ok(guide?.startsWith('# '), `${skillName}/${path}: document title`);
      assert.ok(guide.includes('부분 안내입니다'), `${skillName}/${path}: partial scope notice`);
      assert.equal(await skillDocumentGuide({ name: skillName, files: [path] }, path, body + '\nchanged', ko), null);
      checked++;
    }
  }
  assert.equal(checked, 36);
});

test('new multilingual Skills and edited bundled documents retain source content', async () => {
  for (const description of ['Organize meeting notes', '회의 기록 정리', '整理会议记录']) {
    const skill = { name: 'meeting-notes', description, files: ['SKILL.md'] };
    const body = `# Meeting notes\n\n${description}\n`;
    const original = structuredClone(skill);
    assert.equal(skillPurposeGuide(skill, ko), null);
    assert.equal(skillPurposeGuide(skill, en), null);
    assert.equal(await skillDocumentGuide(skill, 'SKILL.md', body, ko), null);
    assert.equal(await skillDocumentGuide(skill, 'SKILL.md', body, en), null);
    assert.deepEqual(skill, original);
    assert.equal(body, `# Meeting notes\n\n${description}\n`);
  }
  const original = readFileSync(new URL('../skills/api-recon/SKILL.md', import.meta.url), 'utf8');
  const edited = `${original}\nCustom note`;
  assert.equal(await skillDocumentGuide({ name: 'api-recon', files: ['SKILL.md'] }, 'SKILL.md', edited, ko), null);
  assert.ok(edited.endsWith('Custom note'));
});

test('Agent prompt and wrap-up guides are separate and edited source disables defaults', async () => {
  const workerSource = readFileSync(new URL('../agent/worker.go', import.meta.url), 'utf8');
  const defaultWrapup = workerSource.match(/const settleWrapUpPrompt = "([^"\n]+)"/)?.[1];
  assert.ok(defaultWrapup);
  assert.equal(await agentWrapupGuide('worker', '', defaultWrapup, ko), korean.agentContentGuides.worker.wrapup);
  assert.equal(await agentWrapupGuide('worker', 'custom', defaultWrapup, ko), null);
  assert.equal(await agentWrapupGuide('worker', '', 'changed default', ko), null);
  assert.equal(await agentPromptGuide('worker', 'custom prompt', ko), null);
  const source = workerSource.match(/const workerDefaultTmpl = `([^`]+)`/)?.[1];
  assert.ok(source);
  assert.equal(await agentPromptGuide('worker', source, ko), korean.agentContentGuides.worker.prompt);
  assert.notEqual(korean.agentContentGuides.worker.prompt, korean.agentContentGuides.worker.wrapup);
});

test('read-only Agent and Skill guides require known bundled metadata', () => {
  const agent = { key: 'goals', builtin: true, name: '目标拆解', description: '把渗透任务目标拆解成若干独立、可验证的子目标。' };
  assert.equal(agentRoleGuide(agent, ko), korean.builtinAgentDescriptions.goals);
  assert.equal(agentRoleGuide({ ...agent, description: 'User role' }, ko), null);
  const skill = { name: 'api-recon', description: '收集网站API接口时调用该skill。', files: ['SKILL.md'] };
  assert.equal(skillPurposeGuide(skill, ko), korean.skillGuides['api-recon']);
  assert.equal(skillPurposeGuide(skill, en), english.skillGuides['api-recon']);
  assert.equal(skillPurposeGuide({ ...skill, description: 'User changed Skill' }, ko), null);
  assert.equal(skillPurposeGuide({ ...skill, name: 'unknown' }, ko), null);
});

test('synthetic status events keep codes and evidence while UI labels follow locale', () => {
  const events = [
    { kind: 'task', status: 'failed', detail: 'raw backend error' },
    { kind: 'task', status: 'timeout', detail: 'raw timeout evidence' },
    { kind: 'intent', status: 'blocked', detail: 'raw block evidence' },
    { kind: 'approval', status: 'pending', detail: 'raw approval input' },
    { kind: 'approval', status: 'denied', detail: 'raw denial reason' },
    { kind: 'approval', status: 'timeout', detail: 'raw timeout reason' },
  ];
  const original = structuredClone(events);
  for (const event of events) {
    const key = event.kind === 'approval'
      ? `taskDetail.intercept.status.${event.status}`
      : `status.${event.kind}.${event.status}`;
    assert.notEqual(ko(key), key);
    assert.notEqual(en(key), key);
  }
  assert.deepEqual(events, original);
  assert.equal(ko('transcript.tool.failed'), korean.transcript.tool.failed);
  assert.equal(en('transcript.tool.failed'), english.transcript.tool.failed);
});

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
