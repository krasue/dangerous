// 单个模型槽位配置卡片，被 BotEditPage 复用 3 次（主 / 备 1 / 备 2）。
// 沿用 .ui-* 面板；Key 框 type=password + 留空=不修改；切换主模型不清空任何输入值。
import { useState } from 'react';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import type { BotProtocol, SlotInput, SlotView, TestResult } from './botApi';
import { BOT_PROTOCOLS, BOT_PRIVACY_NOTICE } from './botApi';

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
}

export default function BotModelSlotCard(props: BotModelSlotCardProps) {
  const {
    slot, primarySlot, view, value, onChange, botId,
    onTest, onSetPrimary, onClearKey, onDeleteSlot, busy = false,
  } = props;
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<TestResult | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [err, setErr] = useState('');

  const isPrimary = slot === primarySlot;
  const configured = !!view;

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
      <div className="bot-slot-head">
        <span className="ui-title">模型 {slot}</span>
        <span className="ui-chip" data-tone={isPrimary ? 'green' : 'gray'}>
          {isPrimary ? '当前生效 ✓' : '备用'}
        </span>
        {configured && <span className="ui-chip" data-tone={value.enabled ? 'green' : 'gray'}>
          {value.enabled ? '启用' : '停用'}
        </span>}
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

      <div className="ui-form">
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
          <span className="ui-label">Base URL</span>
          <input
            className="ui-input"
            value={value.base_url}
            onChange={(e) => patch({ base_url: e.target.value })}
            placeholder="https://api.deepseek.com/v1 或 http://localhost:11434/v1"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
          />
          <div className="ui-hint">可填完整端点（含 /chat/completions 或 :generateContent），原样使用。</div>
        </label>

        <label className="ui-field">
          <span className="ui-label">模型名</span>
          <input
            className="ui-input"
            value={value.model}
            onChange={(e) => patch({ model: e.target.value })}
            placeholder="自由文本，如 deepseek-chat / qwen3 / gemini-2.5-pro"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
          />
        </label>

        <div className="ui-field">
          <span className="ui-label">API Key</span>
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
          <label className="ui-field">
            <span className="ui-label">temperature</span>
            <label className="bot-check">
              <input type="checkbox" checked={value.temperature_present}
                onChange={(e) => patch({ temperature_present: e.target.checked })} />
              启用该参数（不勾选 = 省略，兼容推理模型）
            </label>
            <input className="ui-input" type="number" step="0.1" min="0" max="2"
              value={value.temperature ?? ''} disabled={!value.temperature_present}
              onChange={(e) => patch({ temperature: e.target.value === '' ? null : Number(e.target.value) })} />
          </label>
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
        <div className="bot-warn">{BOT_PRIVACY_NOTICE}</div>
      </div>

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
