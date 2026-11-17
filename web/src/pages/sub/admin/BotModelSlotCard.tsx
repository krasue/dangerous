// 单个模型槽位配置卡片，被 BotEditPage 复用 3 次（主 / 备 1 / 备 2）。
// 沿用 .ui-* 面板；Key 框 type=password + 留空=不修改；切换主模型不清空任何输入值。
//
// v0.48.0：
//   1. 卡片可折叠（受控：open + onToggleOpen 都由父组件持有）。折叠**只是 UI**，
//      输入值全部在父组件的 inputs 里，这里既不持有也不重建，所以折叠不可能
//      清空 / 重填任何字段，也不会触发保存。收起态保留卡头与一行摘要。
//   2. 隐私声明从本组件删除：三张卡 + 页面两处 = 同一段话重复 5 遍。现在只在
//      BotEditPage 的「运行策略」上方出现一次。
//   3. temperature 那一格原来把 <label className="bot-check"> 套在
//      <label className="ui-field"> 里 —— HTML 不允许 label 嵌套，点内层复选框会
//      连带触发外层 label 的默认行为（焦点乱跳）。外层改成 div。
import { useState } from 'react';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import type { BotProtocol, SlotInput, SlotView, TestResult } from './botApi';
import { BOT_PROTOCOLS } from './botApi';
import { slotSummaryLine } from './botUiLogic';

export interface BotModelSlotCardProps {
  slot: number;
  primarySlot: number;
  /** 已配置的槽位视图（未配置时为 null）。 */
  view: SlotView | null;
  /** 可编辑的输入值，由父组件统一持有 —— 切换主模型时一个字段都不清空。 */
  value: SlotInput;
  onChange: (next: SlotInput) => void;
  /** 新建机器人（尚无 id）时不能测试连接 / 切换主模型。 */
  botId: number | null;
  onTest: (slot: number) => Promise<TestResult>;
  onSetPrimary: (slot: number) => void;
  onClearKey: (slot: number) => void;
  onDeleteSlot: (slot: number) => void;
  busy?: boolean;
  /** 受控折叠态：由父组件决定默认展开哪张、并记住用户的展开/收起选择。 */
  open: boolean;
  onToggleOpen: () => void;
}

export default function BotModelSlotCard(props: BotModelSlotCardProps) {
  const {
    slot, primarySlot, view, value, onChange, botId,
    onTest, onSetPrimary, onClearKey, onDeleteSlot, busy = false,
    open, onToggleOpen,
  } = props;
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<TestResult | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [err, setErr] = useState('');

  const isPrimary = slot === primarySlot;
  const configured = !!view;

  /** 卡头右侧那个「设为主模型」/「已为主模型」是否要占位。 */
  const showPrimaryAction = isPrimary || (botId != null && configured);

  function patch(p: Partial<SlotInput>): void {
    onChange({ ...value, ...p });
  }

  function changeHeader(index: number, p: { key?: string; value?: string }): void {
    const headers = (value.headers ?? []).map((h, i) => (i === index ? { ...h, ...p } : h));
    patch({ headers });
  }

  function addHeader(): void {
    patch({ headers: [...(value.headers ?? []), { key: '', value: '' }] });
  }

  function removeHeader(index: number): void {
    patch({ headers: (value.headers ?? []).filter((_, i) => i !== index) });
  }

  async function runTest(): Promise<void> {
    if (botId == null || testing) return;
    setTesting(true);
    setErr('');
    setTestResult(null);
    try {
      setTestResult(await onTest(slot));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setTesting(false);
    }
  }

  const mask = view?.api_key_last4 ?? '';
  const headerRows = value.headers ?? [];

  return (
    <div className="ui-card bot-slot-card">
      <div className={`bot-slot-head ${open ? '' : 'bot-slot-head--closed'}`}>
        {/* 卡头主体就是一个按钮：点「模型 N / chip / 收起」任意位置都能折叠。
            收起态额外带一行摘要（模型名 · 主机），否则收起后一片空白。 */}
        <button
          type="button"
          className="bot-slot-head-main"
          aria-expanded={open}
          aria-controls={`bot-slot-body-${slot}`}
          onClick={onToggleOpen}
        >
          <span className="ui-title">模型 {slot}</span>
          <span className="ui-chip" data-tone={isPrimary ? 'green' : 'gray'}>
            {isPrimary ? '当前生效 ✓' : '备用'}
          </span>
          {configured && <span className="ui-chip" data-tone={value.enabled ? 'green' : 'gray'}>
            {value.enabled ? '启用' : '停用'}
          </span>}
          <span className="bot-slot-caret" aria-hidden="true">{open ? '收起' : '展开'}</span>
        </button>
        {(!open || showPrimaryAction) && (
          <div className="bot-slot-head-sub">
            {!open && <span className="bot-slot-summary">{slotSummaryLine(value)}</span>}
            {isPrimary ? (
              <span className="bot-slot-primary-tag">已为主模型 · 不可切换</span>
            ) : (
              botId != null && configured && (
                <button
                  type="button"
                  className="ui-btn ui-btn--ghost ui-btn--sm"
                  disabled={busy || !value.enabled}
                  onClick={() => onSetPrimary(slot)}
                >
                  设为主模型
                </button>
              )
            )}
          </div>
        )}
      </div>

      {/* 🔴 折叠只是把这一段摘掉：inputs 始终由父组件持有，既不重建也不提交。 */}
      {open && (
        <div className="ui-form" id={`bot-slot-body-${slot}`}>
          <div className="ui-field">
            <span className="ui-label">协议族</span>
            <div className="ui-seg bot-slot-seg">
              {BOT_PROTOCOLS.map((p) => (
                <button
                  key={p.value}
                  type="button"
                  className={`ui-seg-item ${value.protocol === p.value ? 'is-on' : ''}`}
                  onClick={() => patch({ protocol: p.value as BotProtocol })}
                >
                  {p.label}
                </button>
              ))}
            </div>
            <div className="ui-hint">协议族稳定，厂商 / 本地部署靠下面的 Base URL + 模型名 + 自定义头覆盖。</div>
            {value.protocol === 'codebuddy_cli' && (
              <div className="ui-hint" style={{ color: 'var(--danger, #c0392b)' }}>
                CodeBuddy 模式（强制禁用所有工具，机器人只回答不执行）：下方“CLI 路径 / 桥接地址”填 http(s):// 开头的
                地址 = 远程桥接（CLI 装在另一台机器，API Key 栏填访问令牌）；填本机路径或留空 = 本机执行。
                “模型名”对应 --model，留空用默认。
              </div>
            )}
          </div>

          <label className="ui-field">
            <span className="ui-label">提供商标识（仅备注，可改）</span>
            <input
              className="ui-input"
              value={value.provider_key}
              onChange={(e) => patch({ provider_key: e.target.value })}
              placeholder="custom / deepseek / ollama / azure"
              autoComplete="off"
            />
          </label>

          <label className="ui-field">
            <span className="ui-label">{value.protocol === 'codebuddy_cli' ? 'CLI 路径 / 桥接地址' : 'Base URL'}</span>
            <input
              className="ui-input"
              value={value.base_url}
              onChange={(e) => patch({ base_url: e.target.value })}
              placeholder={value.protocol === 'codebuddy_cli'
                ? 'https://host/api/brain（远程桥接）或 /opt/codebuddy/bin/codebuddy（本机）'
                : 'https://api.deepseek.com/v1 或 http://localhost:11434/v1'}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
            />
            <div className="ui-hint">{value.protocol === 'codebuddy_cli'
              ? 'http(s):// 开头 = 远程桥接地址；否则 = 本机 CLI 路径（留空用 PATH 里的 codebuddy）。'
              : '可填完整端点（含 /chat/completions 或 :generateContent），原样使用。'}</div>
          </label>

          <label className="ui-field">
            <span className="ui-label">模型名</span>
            <input
              className="ui-input"
              value={value.model}
              onChange={(e) => patch({ model: e.target.value })}
              placeholder={value.protocol === 'codebuddy_cli'
                ? '留空 = CLI 默认模型，或填模型别名（如 sonnet）'
                : '自由文本，如 deepseek-chat / qwen3 / gemini-2.5-pro'}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
            />
          </label>

          <div className="ui-field">
            <span className="ui-label">{value.protocol === 'codebuddy_cli'
              ? '访问令牌（桥接模式用）' : 'API Key'}</span>
            {value.protocol === 'codebuddy_cli' && (
              <div className="ui-hint">远程桥接模式下填桥接口的 Bearer 令牌；本机 CLI 模式留空。</div>
            )}
            {view?.api_key_set && mask ? (
              <div className="bot-key-mask">
                <span className="ui-val">{mask}</span>
                <span className="ui-hint">已保存 · 留空 = 不修改</span>
              </div>
            ) : (
              <div className="ui-hint">未配置（本地部署可留空）</div>
            )}
            <input
              className="ui-input"
              type="password"
              value={value.api_key ?? ''}
              onChange={(e) => patch({ api_key: e.target.value })}
              placeholder="留空 = 不修改；填写即覆盖"
              autoComplete="new-password"
              spellCheck={false}
            />
            {botId != null && configured && (
              <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm bot-key-clear"
                disabled={busy} onClick={() => setConfirmClear(true)}>
                清除 Key / 自定义头
              </button>
            )}
          </div>

          <div className="ui-field">
            <span className="ui-label">自定义请求头</span>
            {headerRows.map((h, i) => (
              <div className="bot-header-row" key={`h-${i}-${h.key}`}>
                <input
                  className="ui-input"
                  value={h.key}
                  onChange={(e) => changeHeader(i, { key: e.target.value })}
                  placeholder="键，如 api-key / x-api-key"
                  autoComplete="off"
                  autoCapitalize="none"
                  spellCheck={false}
                />
                <input
                  className="ui-input"
                  type="password"
                  value={h.value}
                  onChange={(e) => changeHeader(i, { value: e.target.value })}
                  placeholder="值留空 = 不修改"
                  autoComplete="new-password"
                  spellCheck={false}
                />
                <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
                  onClick={() => removeHeader(i)} aria-label="删除请求头">删除</button>
              </div>
            ))}
            <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm" onClick={addHeader}>
              + 添加请求头
            </button>
            <div className="ui-hint">值按密文处理，只回显「是否已设置」；禁用 Host / Content-Length / Transfer-Encoding / Connection。</div>
          </div>

          <div className="bot-slot-num-row">
            {/* div 而不是 label：这里面已经有一个 label.bot-check，
                再套一层 label 就是非法嵌套（点复选框会连带触发外层 label）。 */}
            <div className="ui-field">
              <span className="ui-label">temperature</span>
              <label className="bot-check">
                <input type="checkbox" checked={value.temperature_present}
                  onChange={(e) => patch({ temperature_present: e.target.checked })} />
                启用该参数（不勾选 = 省略，兼容推理模型）
              </label>
              <input className="ui-input" type="number" step="0.1" min="0" max="2"
                value={value.temperature ?? ''} disabled={!value.temperature_present}
                onChange={(e) => patch({ temperature: e.target.value === '' ? null : Number(e.target.value) })} />
            </div>
            <label className="ui-field">
              <span className="ui-label">max_tokens</span>
              <input className="ui-input" type="number" min="1"
                value={value.max_tokens ?? ''}
                onChange={(e) => patch({ max_tokens: e.target.value === '' ? null : Number(e.target.value) })} />
            </label>
            <label className="ui-field">
              <span className="ui-label">超时(ms)</span>
              <input className="ui-input" type="number" min="1000" max="120000"
                value={value.timeout_ms ?? ''}
                placeholder="留空继承机器人默认"
                onChange={(e) => patch({ timeout_ms: e.target.value === '' ? null : Number(e.target.value) })} />
            </label>
            <label className="ui-field">
              <span className="ui-label">上下文条数</span>
              <input className="ui-input" type="number" min="0" max="50"
                value={value.context_turns ?? ''}
                placeholder="留空继承机器人默认"
                onChange={(e) => patch({ context_turns: e.target.value === '' ? null : Number(e.target.value) })} />
            </label>
          </div>

          <label className="ui-field">
            <span className="ui-label">System Prompt</span>
            <textarea
              className="ui-input"
              value={value.system_prompt}
              onChange={(e) => patch({ system_prompt: e.target.value })}
              placeholder="可写：直接给结论、不要输出思考过程"
              style={{ minHeight: 68 }}
            />
          </label>

          <div className="bot-slot-switches">
            <label className="bot-check">
              <input type="checkbox" checked={value.enabled}
                onChange={(e) => patch({ enabled: e.target.checked })} />
              启用槽位（停用仍保留配置，但不可设为主）
            </label>
            <label className="bot-check">
              <input type="checkbox" checked={value.stream}
                onChange={(e) => patch({ stream: e.target.checked })} />
              服务端流式接收
            </label>
            <span className="ui-hint">仅影响服务端接收速度，对外仍一次性发出一条消息。</span>
          </div>

          <div className="bot-slot-actions">
            <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
              disabled={botId == null || testing || busy} onClick={() => void runTest()}>
              {testing ? '测试中…' : '测试连接'}
            </button>
            {botId != null && slot !== 1 && (
              <button type="button" className="ui-btn ui-btn--danger ui-btn--sm"
                disabled={busy} onClick={() => setConfirmDelete(true)}>
                删除备用槽
              </button>
            )}
          </div>

          {testResult && (
            <div className="bot-test-result" data-kind={testResult.ok ? 'ok' : 'error'}>
              <span className="ui-chip" data-tone={testResult.ok ? 'green' : 'red'}>
                {testResult.ok ? '✓ 成功' : '✗ 失败'}
              </span>
              <span>{testResult.http_status} · {testResult.elapsed_ms} ms · {testResult.model_echo}</span>
              <span className="bot-test-msg">{testResult.message}</span>
            </div>
          )}
          {err && <div className="banner" data-kind="error">{err}</div>}
        </div>
      )}

      <ConfirmDialog
        open={confirmClear}
        danger
        title="清除凭据"
        message="将清除该槽位的 API Key 与自定义请求头的值（需重新填写才能调用）。此操作需二次确认。"
        onCancel={() => setConfirmClear(false)}
        onConfirm={() => { setConfirmClear(false); onClearKey(slot); }}
      />
      <ConfirmDialog
        open={confirmDelete}
        danger
        title={`删除模型 ${slot}`}
        message="该备用槽的配置将被删除（模型 1 不可删除）。删除后不影响其他两份配置。"
        onCancel={() => setConfirmDelete(false)}
        onConfirm={() => { setConfirmDelete(false); onDeleteSlot(slot); }}
      />
    </div>
  );
}
