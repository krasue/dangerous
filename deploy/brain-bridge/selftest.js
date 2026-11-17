'use strict';
// brain.js 解析逻辑自检：不依赖服务器，node deploy/<N2_MACHINE>-brain/selftest.js
const assert = require('assert');
const { parseCodeBuddyOutput } = require('./brain');

let pass = 0;
function ok(name, fn) { fn(); pass++; console.log('  ok  ' + name); }

console.log('brain.js 输出解析自检：');

ok('新版数组：取 type=result 的 result', () => {
  const raw = JSON.stringify([
    { type: 'message', role: 'user', content: [{ type: 'input_text', text: '<system-reminder>memory</system-reminder>' }] },
    { type: 'reasoning' },
    { type: 'message', role: 'assistant', content: [{ type: 'output_text', text: '收到' }] },
    { type: 'result', subtype: 'success', result: '收到' },
  ]);
  assert.strictEqual(parseCodeBuddyOutput(raw).result, '收到');
});

ok('新版数组：thinking/回显不进答案', () => {
  const raw = JSON.stringify([
    { type: 'message', role: 'assistant', content: [{ type: 'output_text', text: '内部思考' }] },
    { type: 'result', subtype: 'success', result: '干净答案' },
  ]);
  assert.strictEqual(parseCodeBuddyOutput(raw).result, '干净答案');
});

ok('新版数组：subtype 非 success 判错', () => {
  const raw = JSON.stringify([{ type: 'result', subtype: 'error_max_turns', result: '' }]);
  assert.ok(parseCodeBuddyOutput(raw).error);
});

ok('新版数组：无 result 事件时兜底 assistant 消息', () => {
  const raw = JSON.stringify([
    { type: 'message', role: 'assistant', content: [{ type: 'output_text', text: '兜底答案' }] },
  ]);
  assert.strictEqual(parseCodeBuddyOutput(raw).result, '兜底答案');
});

ok('旧版单对象：result 字段', () => {
  assert.strictEqual(parseCodeBuddyOutput('{"result":"旧版答案","session_id":"s"}').result, '旧版答案');
});

ok('旧版单对象：is_error 判错', () => {
  assert.ok(parseCodeBuddyOutput('{"is_error":true,"result":"出错"}').error);
});

ok('非 JSON 判错', () => {
  assert.ok(parseCodeBuddyOutput('not json').error);
});

ok('空数组判错', () => {
  assert.ok(parseCodeBuddyOutput('[]').error);
});

console.log(`\n全部通过：${pass} 项`);
