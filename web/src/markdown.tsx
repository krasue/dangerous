// Markdown 渲染器（v0.33.0 / 公众号）。
//
// 为什么自己写而不是引一个库：本项目的浏览器下限是 iOS 11 / Chromium 66
// （见 MEMORY 的「代码必须兼容所有手机浏览器」铁律）。主流 md 编辑器/渲染器
// 目前普遍要求 ES2020 + ResizeObserver + 现代 CSS，最流行的那个装完后静态
// 资源 23MB、还要在运行时从 CDN 按需加载子模块 —— 对一个挂在 cpolar 后面的
// 私人站点，这两条都不可接受。所以这里用 React 元素直接产出 DOM：
//   · 零依赖、零 innerHTML，天然不给你 XSS 的机会；
//   · 产物是 React 节点而不是 HTML 字符串，将来换渲染器也不用改调用方。
//
// 覆盖的语法（公众号实际会用到的那一套）：
//   标题 1–6 / 粗体 / 斜体 / 删除线 / 行内代码 / 围栏代码块 / 引用 /
//   有序与无序列表（含任务列表）/ 表格 / 链接 / 图片 / 分隔线 / 转义 / 硬换行。
//
// 🔴 不认识的行一律当普通段落输出，绝不丢弃 —— 丢内容比排版难看严重得多。
import type { ReactNode } from 'react';
import { ImageMessage } from './components/ImageMessage';
import { safeHref } from './safe-href';

// ── 行内 ──────────────────────────────────────────────

/** 把 /api/v1/images/<blob_id> 解析成 blob_id；不是这个前缀返回 null。 */
function blobIdOf(url: string): string | null {
  const m = /^\/api\/v1\/images\/([A-Za-z0-9_]+)$/.exec(url.trim());
  return m ? m[1] : null;
}

/**
 * 行内解析。
 *
 * 顺序是有讲究的：先处理代码（`**` 在代码里不该变粗），再处理图片与链接，
 * 最后才是强调。反过来会让 `[a](b)` 里的下划线被当成斜体。
 */
function renderInline(text: string, keyBase: string): ReactNode[] {
  const out: ReactNode[] = [];
  let buf = '';
  let i = 0;
  let n = 0;
  const flush = () => {
    if (buf) {
      out.push(buf);
      buf = '';
    }
  };
  while (i < text.length) {
    const ch = text[i];

    // 转义：\* \_ \` \[ 等，原样输出后一个字符。
    if (ch === '\\' && i + 1 < text.length) {
      buf += text[i + 1];
      i += 2;
      continue;
    }

    // 行内代码：`code`
    if (ch === '`') {
      const end = text.indexOf('`', i + 1);
      if (end > i) {
        flush();
        out.push(<code key={`c${keyBase}${n++}`}>{text.slice(i + 1, end)}</code>);
        i = end + 1;
        continue;
      }
    }

    // 图片：![alt](url)
    if (ch === '!' && text[i + 1] === '[') {
      const close = text.indexOf(']', i + 2);
      if (close > 0 && text[close + 1] === '(') {
        const paren = text.indexOf(')', close + 2);
        if (paren > 0) {
          const alt = text.slice(i + 2, close);
          const url = text.slice(close + 2, paren);
          flush();
          const blob = blobIdOf(url);
          if (blob) {
            // 站内图片：走带 Bearer 的取图组件，不把 token 写进 URL。
            out.push(<ImageMessage key={`i${keyBase}${n++}`} blobId={blob} />);
          } else {
            // 站外图片不自动加载：加载就等于把读者的 IP 与阅读行为送给第三方。
            //
            // 🔴 href 必须过白名单（v0.38.5）：![alt](javascript:...) 在改动前
            // 是一条可执行的链接。协议不合法时退化成纯文本 —— **不丢内容**，
            // 读者至少还能看到 alt 文字。
            const href = safeHref(url);
            const label = alt || '（外部图片）';
            out.push(
              href === null ? (
                <span key={`i${keyBase}${n++}`}>{label}</span>
              ) : (
                <a key={`i${keyBase}${n++}`} href={href} target="_blank" rel="noreferrer noopener">
                  {label}
                </a>
              ),
            );
          }
          i = paren + 1;
          continue;
        }
      }
    }

    // 链接：[text](url)
    if (ch === '[') {
      const close = text.indexOf(']', i + 1);
      if (close > 0 && text[close + 1] === '(') {
        const paren = text.indexOf(')', close + 2);
        if (paren > 0) {
          const label = text.slice(i + 1, close);
          const url = text.slice(close + 2, paren);
          flush();
          // 同图片分支：href 过白名单，非法协议退化成纯文本（内容不丢）。
          const href = safeHref(url);
          const body = renderInline(label, `${keyBase}a${n}`);
          out.push(
            href === null ? (
              <span key={`a${keyBase}${n++}`}>{body}</span>
            ) : (
              <a key={`a${keyBase}${n++}`} href={href} target="_blank" rel="noreferrer noopener">
                {body}
              </a>
            ),
          );
          i = paren + 1;
          continue;
        }
      }
    }

    // 强调：**bold** / __bold__ / *it* / _it_ / ~~del~~
    const pairs: Array<[string, string, 'strong' | 'em' | 'del']> = [
      ['**', '**', 'strong'],
      ['__', '__', 'strong'],
      ['~~', '~~', 'del'],
      ['*', '*', 'em'],
      ['_', '_', 'em'],
    ];
    let matched = false;
    for (const [open, closeTok, tag] of pairs) {
      if (!text.startsWith(open, i)) continue;
      const end = text.indexOf(closeTok, i + open.length);
      // 空内容或紧邻空白都当作普通字符：`a * b * c` 不该变成斜体。
      if (end <= i + open.length) continue;
      const inner = text.slice(i + open.length, end);
      if (!inner.trim()) continue;
      flush();
      const child = renderInline(inner, `${keyBase}s${n}`);
      if (tag === 'strong') out.push(<strong key={`s${keyBase}${n++}`}>{child}</strong>);
      else if (tag === 'em') out.push(<em key={`s${keyBase}${n++}`}>{child}</em>);
      else out.push(<del key={`s${keyBase}${n++}`}>{child}</del>);
      i = end + closeTok.length;
      matched = true;
      break;
    }
    if (matched) continue;

    buf += ch;
    i += 1;
  }
  flush();
  return out;
}

// ── 块级 ──────────────────────────────────────────────

interface Block {
  kind: 'p' | 'h' | 'hr' | 'code' | 'quote' | 'ul' | 'ol' | 'table';
  level?: number;
  lang?: string;
  lines?: string[];
  items?: string[];
  rows?: string[][];
}

function splitRow(line: string): string[] {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|')) s = s.slice(0, -1);
  return s.split('|').map((c) => c.trim());
}

const RE_HR = /^ {0,3}([-*_])(?:\s*\1){2,}\s*$/;
const RE_H = /^ {0,3}(#{1,6})\s+(.*)$/;
const RE_UL = /^ {0,3}[-*+]\s+(.*)$/;
const RE_OL = /^ {0,3}(\d{1,9})[.)]\s+(.*)$/;
const RE_FENCE = /^ {0,3}(```+|~~~+)\s*([A-Za-z0-9_+-]*)\s*$/;
const RE_TABLE_SEP = /^ {0,3}\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/;

/** 把源文切成块。逐行扫描，比一次性正则更容易解释，也不会回溯炸栈。 */
function parseBlocks(src: string): Block[] {
  const lines = src.replace(/\r\n?/g, '\n').split('\n');
  const blocks: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];

    if (!line.trim()) {
      i += 1;
      continue;
    }

    // 围栏代码块：一直吃到同种围栏结束。没闭合就吃到文件尾（不吞内容）。
    const fence = RE_FENCE.exec(line);
    if (fence) {
      const mark = fence[1][0];
      const body: string[] = [];
      i += 1;
      while (i < lines.length) {
        const f2 = RE_FENCE.exec(lines[i]);
        if (f2 && f2[1][0] === mark) {
          i += 1;
          break;
        }
        body.push(lines[i]);
        i += 1;
      }
      blocks.push({ kind: 'code', lang: fence[2] || '', lines: body });
      continue;
    }

    if (RE_HR.test(line)) {
      blocks.push({ kind: 'hr' });
      i += 1;
      continue;
    }

    const h = RE_H.exec(line);
    if (h) {
      blocks.push({ kind: 'h', level: h[1].length, lines: [h[2]] });
      i += 1;
      continue;
    }

    // 表格：本行是 |…| 且下一行是分隔行。
    if (line.includes('|') && i + 1 < lines.length && RE_TABLE_SEP.test(lines[i + 1])) {
      const rows: string[][] = [splitRow(line)];
      i += 2;
      while (i < lines.length && lines[i].includes('|') && lines[i].trim()) {
        rows.push(splitRow(lines[i]));
        i += 1;
      }
      blocks.push({ kind: 'table', rows });
      continue;
    }

    // 引用：连续的 > 行合成一块（内部按段落处理）。
    if (/^ {0,3}>/.test(line)) {
      const body: string[] = [];
      while (i < lines.length && /^ {0,3}>/.test(lines[i])) {
        body.push(lines[i].replace(/^ {0,3}>\s?/, ''));
        i += 1;
      }
      blocks.push({ kind: 'quote', lines: body });
      continue;
    }

    if (RE_UL.test(line)) {
      const items: string[] = [];
      while (i < lines.length && RE_UL.test(lines[i])) {
        items.push(RE_UL.exec(lines[i])![1]);
        i += 1;
      }
      blocks.push({ kind: 'ul', items });
      continue;
    }

    if (RE_OL.test(line)) {
      const items: string[] = [];
      while (i < lines.length && RE_OL.test(lines[i])) {
        items.push(RE_OL.exec(lines[i])![2]);
        i += 1;
      }
      blocks.push({ kind: 'ol', items });
      continue;
    }

    // 段落：吃到空行 / 下一个块起始。
    const para: string[] = [line];
    i += 1;
    while (i < lines.length) {
      const l = lines[i];
      if (!l.trim()) break;
      if (RE_FENCE.test(l) || RE_H.test(l) || RE_HR.test(l) || RE_UL.test(l) || RE_OL.test(l)) break;
      if (/^ {0,3}>/.test(l)) break;
      para.push(l);
      i += 1;
    }
    blocks.push({ kind: 'p', lines: para });
  }
  return blocks;
}

/** 段落内的换行：行尾两个空格 = 硬换行（Markdown 的规则），其余按空格接。 */
function joinParagraph(lines: string[]): string[] {
  return lines.map((l) => (/\s{2,}$/.test(l) ? l.trimEnd() + '\u0000' : l.trim()));
}

function renderBlock(b: Block, idx: number): ReactNode {
  const key = `b${idx}`;
  switch (b.kind) {
    case 'hr':
      return <hr key={key} />;
    case 'code':
      return (
        <pre key={key} className="md-pre">
          <code>{((b.lines || []).join('\n'))}</code>
        </pre>
      );
    case 'h': {
      const level = b.level || 1;
      const inner = renderInline((b.lines || [''])[0], key);
      if (level === 1) return <h1 key={key}>{inner}</h1>;
      if (level === 2) return <h2 key={key}>{inner}</h2>;
      if (level === 3) return <h3 key={key}>{inner}</h3>;
      if (level === 4) return <h4 key={key}>{inner}</h4>;
      if (level === 5) return <h5 key={key}>{inner}</h5>;
      return <h6 key={key}>{inner}</h6>;
    }
    case 'quote':
      return (
        <blockquote key={key}>
          {(b.lines || []).map((l, j) =>
            l.trim() ? <p key={`${key}q${j}`}>{renderInline(l, `${key}q${j}`)}</p> : null,
          )}
        </blockquote>
      );
    case 'ul':
      return (
        <ul key={key} className={(b.items || []).some((t) => /^\[[ xX]\]/.test(t)) ? 'md-tasks' : undefined}>
          {(b.items || []).map((t, j) => {
            const task = /^\[([ xX])\]\s*(.*)$/.exec(t);
            if (task) {
              return (
                <li key={`${key}l${j}`} className="md-task">
                  <input type="checkbox" checked={task[1].toLowerCase() === 'x'} readOnly tabIndex={-1} />{' '}
                  {renderInline(task[2], `${key}l${j}`)}
                </li>
              );
            }
            return <li key={`${key}l${j}`}>{renderInline(t, `${key}l${j}`)}</li>;
          })}
        </ul>
      );
    case 'ol':
      return (
        <ol key={key}>
          {(b.items || []).map((t, j) => (
            <li key={`${key}l${j}`}>{renderInline(t, `${key}l${j}`)}</li>
          ))}
        </ol>
      );
    case 'table': {
      const rows = b.rows || [];
      if (!rows.length) return null;
      const head = rows[0];
      const body = rows.slice(1);
      return (
        <div key={key} className="md-table-wrap">
          <table>
            <thead>
              <tr>
                {head.map((c, j) => (
                  <th key={`${key}h${j}`}>{renderInline(c, `${key}h${j}`)}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {body.map((r, rj) => (
                <tr key={`${key}r${rj}`}>
                  {head.map((_, cj) => (
                    <td key={`${key}r${rj}c${cj}`}>{renderInline(r[cj] || '', `${key}r${rj}c${cj}`)}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    }
    default: {
      const parts = joinParagraph(b.lines || []);
      return (
        <p key={key}>
          {parts.map((l, j) => {
            const hard = l.endsWith('\u0000');
            const text = hard ? l.slice(0, -1) : l;
            return (
              <span key={`${key}p${j}`}>
                {renderInline(text, `${key}p${j}`)}
                {hard ? <br /> : j < parts.length - 1 ? ' ' : null}
              </span>
            );
          })}
        </p>
      );
    }
  }
}

export interface MarkdownProps {
  source: string;
  className?: string;
}

/** 只读渲染。用于文章详情页与编辑器预览。 */
export function Markdown({ source, className }: MarkdownProps) {
  const blocks = parseBlocks(source || '');
  return <div className={`md-body ${className || ''}`.trim()}>{blocks.map(renderBlock)}</div>;
}

export default Markdown;
