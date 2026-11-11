// 公众号编辑器（v0.33.0 / P5-3；v0.38.5 改为块式所见即所得）。
//
// ══ 为什么是「块模型 + 双层渲染」而不是 contentEditable ══
//
// 产品要求正文存 Markdown 源文（「文件为 md 格式」），而正文又必须是所见即所得。
// 真正基于 contentEditable 的富文本 md 编辑器在浏览器下限（iOS 11 / Chromium 66 /
// 微信 X5）上普遍不可用：Selection / Range / execCommand 在这些内核里行为不一致，
// 而且它们最终都靠 innerHTML 回吐一份「看起来像 HTML 的富文本」，再反推 md 时
// 一定会丢东西。所以这里用块模型：
//
//   · 正文 = Block[]，每块自己知道自己是什么（标题 / 段落 / 列表 / 引用 / 代码 /
//     图片 / 表格 / 导语）；
//   · 每块有两态：**渲染态**走现成的 <Markdown> 组件（外层就是 .md-body），所以
//     编辑器里看到的就是阅读页的排版；**编辑态**是一个 textarea；
//   · 显示与保存共用同一个函数：渲染态渲染的 md 片段 = serializeBlock(block)，
//     也就是「你看到的那一段」和「写进正文的那一段」逐字节相同；
//   · 保存时 serializeBlocks 拼回完整 md，POST/PATCH 的 body 字段内容因此和
//     改造前完全一致 —— 后端、接口、blob_ids 逻辑一行没动。
//
// ══ 铁律 ══
//
// 1. **绝不丢内容**。识别不了的构造（缩进代码、嵌套列表、HTML 片段、奇怪的引用）
//    一律降级成 para 保留原文 —— 丢内容比排版难看严重得多。`---` 分隔线也走这条
//    路：它落在 para 里，渲染时仍是 <hr>，导出时仍是 `---`，一处都没少。
// 2. **parseBlocks / serializeBlocks 必须互逆**：md → blocks → md 之后再跑一遍
//    结果不变（round-trip 自测见提交报告）。所以块模型里带了 level / lang /
//    alt / ordered 这些「看起来多余」的字段 —— 少了它们，`### ` 会降级成 `## `、
//    `- 项` 会变成 `1. 项`，对已有文章就是实打实的内容变形。
// 3. 标题上限是 **100**（与后端 maxArticleTitleRunes 一致），不是设计稿上的 30。
//    已有文章标题可能超过 30 字，降了上限会让它们改不了、存不了。
// 4. 随机 id 走 src/uuid.ts 的 newId()，禁用 crypto.randomUUID（iOS < 15.4 没有）。
//    禁用 API 清单由 server/internal/httpapi/browser_compat_test.go 强制。
// 5. 工具栏用「基于 textarea 选区的插入」，不用 execCommand：execCommand 对
//    textarea 只支持一部分，且在 X5 内核上表现不一致。
// 6. 插入图片是「先上传拿 blob_id，再把 ![](/api/v1/images/<id>) 落到正文」，
//    正文里永远不出现 base64 —— 否则一篇带图的文章会有几 MB 的正文。保存时把
//    正文里出现的 blob_id 一并提交，服务端据此登记 article_images，图片的读权限
//    就是靠这张表反查的。
import type { ReactNode } from 'react';
import { Fragment, memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { api } from '../../api';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { ImageMessage } from '../../components/ImageMessage';
import { Markdown } from '../../markdown';
import type { ArticleView } from '../../types';
import type { CompressOptions } from '../../upload';
import { CHAT_IMAGE_OPTIONS, COVER_IMAGE_OPTIONS, compressImage, uploadArticleImage } from '../../upload';
import { newId } from '../../uuid';
import SubPage, { useSubNav } from '../SubPage';

/** 与服务端 maxArticleBodyRunes 一致。 */
const MAX_BODY = 100000;
/** 与服务端 maxArticleTitleRunes 一致。设计稿上的 30 是排版数字，不是上限。 */
const MAX_TITLE = 100;
/** 与服务端 maxArticleSummaryRunes 一致。 */
const MAX_SUMMARY = 200;

/** 从正文里抽出所有 /api/v1/images/<blob_id> 引用，保持出现顺序、去重。 */
export function blobIdsOf(body: string): string[] {
  const out: string[] = [];
  const seen: Record<string, true> = {};
  const re = /\/api\/v1\/images\/([A-Za-z0-9_]+)/g;
  let m = re.exec(body);
  while (m) {
    if (!seen[m[1]]) {
      seen[m[1]] = true;
      out.push(m[1]);
    }
    m = re.exec(body);
  }
  return out;
}

// ── 块模型开始 ────────────────────────────────────────────────────────────
// 本区间是纯 TS（不引用 React、不碰 DOM），因此可以单独抽出来跑 round-trip 自测。
// 注意用「锚定行首」的 awk：下面的注释里也出现了这两个词，sed 的范围会提前闭合。
//   awk '/^\/\/ ── 块模型开始/{f=1} f{print} /^\/\/ ── 块模型结束/{f=0}' \
//     ArticleEditPage.tsx > /tmp/rt/blocks.ts
// 唯一的对外依赖是 newId()（id 生成），自测时在前面贴一个桩函数即可。

/** 块类型。`intro` 是「导语」：md 上仍是 `> 文本`，只按「是不是文档第一个块」区分。 */
export type BlockKind = 'intro' | 'heading' | 'para' | 'list' | 'quote' | 'code' | 'image' | 'table';

export interface Block {
  /** 前端稳定标识，只用于 React key 与「当前块」，不落库。 */
  id: string;
  kind: BlockKind;
  /** heading / para / quote / intro / code 的文本；image 存 blob_id。 */
  text: string;
  /** list 的条目。 */
  items?: string[];
  /** table 的行，rows[0] 是表头。 */
  rows?: string[][];
  /**
   * table 的**原始分隔行**（如 `|:---|---:|`），原样保留。
   *
   * 对齐语法只存在于这一行里：不存它就只能回吐默认的 `| --- |`，
   * 一篇带居中/右对齐的表格「打开一次点保存，对齐就没了」—— 对已有文章
   * 是可见的排版变形，不能接受。新建表格时为 undefined，回吐默认值。
   */
  sep?: string;
  /** heading 的层级 1–6，默认 2（工具栏插入的就是 2）。 */
  level?: number;
  /** code 的围栏语言，可能是空串。 */
  lang?: string;
  /** image 的 alt 文本，可能是空串。 */
  alt?: string;
  /** list 是否有序：true 导出 `1. 2. 3.`，false 导出 `- `。 */
  ordered?: boolean;
}

/** 生成块 id。禁 crypto.randomUUID（iOS<15.4），走 uuid.ts 的三级降级。 */
function nextBlockId(): string {
  return 'b_' + newId();
}

// 与 markdown.tsx 里的解析规则保持一致，否则「编辑器怎么切块」和「渲染器怎么切块」
// 会给出两套结果，用户就会看到「编辑器里是一段、发出去变成两段」。
const RE_FENCE = /^ {0,3}(```+|~~~+)\s*([A-Za-z0-9_+.-]*)\s*$/;
const RE_ATX = /^ {0,3}(#{1,6})\s+(.*)$/;
const RE_ATX_BARE = /^ {0,3}(#{1,6})$/;
const RE_QUOTE = /^ {0,3}>[ \t]?(.*)$/;
// 列表标记必须顶格：带缩进的 `- 项`（嵌套列表）不认，落进 para 原样保留。
const RE_UL = /^([-*+])[ \t]+(.*)$/;
const RE_OL = /^(\d{1,9})[.)][ \t]+(.*)$/;
const RE_HR = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
const RE_IMAGE = /^!\[([^\]]*)\]\(\/api\/v1\/images\/([A-Za-z0-9_]+)\)$/;
const RE_TABLE_SEP = /^ {0,3}\|?[ \t]*:?-{2,}:?[ \t]*(\|[ \t]*:?-{2,}:?[ \t]*)*\|?[ \t]*$/;

/** 拆表格行。与 markdown.tsx 的 splitRow 同语义（不处理 `\|` 转义，保持左右一致）。 */
function splitTableRow(line: string): string[] {
  let s = line.trim();
  if (s.charAt(0) === '|') s = s.slice(1);
  if (s.charAt(s.length - 1) === '|') s = s.slice(0, -1);
  const cells = s.split('|');
  for (let k = 0; k < cells.length; k++) cells[k] = cells[k].trim();
  return cells;
}

/** 表格起始判定：本行含 `|`，下一行是含 `|` 的分隔行。 */
function isTableStart(lines: string[], i: number): boolean {
  if (i + 1 >= lines.length) return false;
  const head = lines[i];
  const sep = lines[i + 1];
  if (head.indexOf('|') < 0 || sep.indexOf('|') < 0) return false;
  return RE_TABLE_SEP.test(sep);
}

/** 这一行是不是某个块的起点（段落扫到它就断开）。 */
function startsBlockAt(lines: string[], i: number): boolean {
  const l = lines[i];
  if (
    RE_FENCE.test(l) ||
    RE_ATX.test(l) ||
    RE_ATX_BARE.test(l) ||
    RE_HR.test(l) ||
    RE_QUOTE.test(l) ||
    RE_UL.test(l) ||
    RE_OL.test(l) ||
    RE_IMAGE.test(l)
  ) {
    return true;
  }
  return isTableStart(lines, i);
}

/**
 * Markdown → 块数组。
 *
 * 切块规则与渲染器一致；认不出来的行一律并进 para（原文照抄），绝不丢弃。
 */
export function parseBlocks(md: string): Block[] {
  const lines = (md || '').replace(/\r\n?/g, '\n').split('\n');
  const out: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];

    if (!line.trim()) {
      i += 1;
      continue;
    }

    // 围栏代码：吃到同种围栏为止；没闭合就吃到文件尾（不吞内容）。
    const fence = RE_FENCE.exec(line);
    if (fence) {
      const mark = fence[1].charAt(0);
      const body: string[] = [];
      i += 1;
      while (i < lines.length) {
        const close = RE_FENCE.exec(lines[i]);
        if (close && close[1].charAt(0) === mark) {
          i += 1;
          break;
        }
        body.push(lines[i]);
        i += 1;
      }
      out.push({ id: nextBlockId(), kind: 'code', text: body.join('\n'), lang: fence[2] || '' });
      continue;
    }

    // 分隔线（`---` / `***` / `___`）不单列一种块类型：留成单行段落即可 ——
    // 渲染时它仍是 <hr>（渲染器认这行），导出时仍是同一行。少一种块类型，
    // 就少一处「改完结构把内容弄丢」的机会。
    if (RE_HR.test(line)) {
      out.push({ id: nextBlockId(), kind: 'para', text: line.trimEnd() });
      i += 1;
      continue;
    }

    const atx = RE_ATX.exec(line);
    const atxBare = atx ? null : RE_ATX_BARE.exec(line);
    if (atx || atxBare) {
      const marks = atx ? atx[1] : atxBare ? atxBare[1] : '##';
      out.push({
        id: nextBlockId(),
        kind: 'heading',
        text: atx ? atx[2].trimEnd() : '',
        level: marks.length,
      });
      i += 1;
      continue;
    }

    if (isTableStart(lines, i)) {
      const rows: string[][] = [splitTableRow(line)];
      // 分隔行整行原文留着（见 Block.sep 的注释）：`|:---:|` 的对齐信息只在这。
      const sep = lines[i + 1];
      i += 2;
      while (i < lines.length && lines[i].trim() && lines[i].indexOf('|') >= 0) {
        rows.push(splitTableRow(lines[i]));
        i += 1;
      }
      out.push({ id: nextBlockId(), kind: 'table', text: '', rows, sep });
      continue;
    }

    if (RE_QUOTE.test(line)) {
      const body: string[] = [];
      while (i < lines.length && RE_QUOTE.test(lines[i])) {
        const m = RE_QUOTE.exec(lines[i]);
        body.push(m ? m[1] : '');
        i += 1;
      }
      // 导语 = 文档最开头的引用块。md 里没有「导语」这种语法，位置是唯一可靠的
      // 判据：文章开头那段引文，读者看到的就是导语。
      out.push({
        id: nextBlockId(),
        kind: out.length === 0 ? 'intro' : 'quote',
        text: body.join('\n'),
      });
      continue;
    }

    const im = RE_IMAGE.exec(line);
    if (im) {
      out.push({ id: nextBlockId(), kind: 'image', text: im[2], alt: im[1] });
      i += 1;
      continue;
    }

    const ol = RE_OL.exec(line);
    if (ol) {
      const items: string[] = [ol[2]];
      i += 1;
      while (i < lines.length) {
        const m = RE_OL.exec(lines[i]);
        if (!m) break;
        items.push(m[2]);
        i += 1;
      }
      out.push({ id: nextBlockId(), kind: 'list', text: '', items, ordered: true });
      continue;
    }

    const ul = RE_UL.exec(line);
    if (ul) {
      const items: string[] = [ul[2]];
      i += 1;
      while (i < lines.length) {
        const m = RE_UL.exec(lines[i]);
        if (!m) break;
        items.push(m[2]);
        i += 1;
      }
      // 无序列表要记住「无序」：不然已有的 `- 项` 一进编辑器就被改成 `1. 项`，
      // 对老文章就是可见的排版变形（弹点变数字）。
      out.push({ id: nextBlockId(), kind: 'list', text: '', items, ordered: false });
      continue;
    }

    // 段落：吃到空行或下一个块的起点。行首缩进与行尾两个空格（硬换行）原样保留，
    // 所以「缩进代码」「HTML 片段」「奇怪引用」全都完整留在这里。
    const para: string[] = [line];
    i += 1;
    while (i < lines.length) {
      if (!lines[i].trim()) break;
      if (startsBlockAt(lines, i)) break;
      para.push(lines[i]);
      i += 1;
    }
    out.push({ id: nextBlockId(), kind: 'para', text: para.join('\n') });
  }
  return out;
}

/** 重复字符 n 次（不用 String.prototype.repeat 以外的技巧，纯手动最稳）。 */
function repeatChar(ch: string, n: number): string {
  let s = '';
  for (let k = 0; k < n; k++) s += ch;
  return s;
}

/** 单行表格：`| a | b |`。 */
function tableRowLine(cells: string[]): string {
  const out: string[] = [];
  for (let k = 0; k < cells.length; k++) out.push((cells[k] || '').trim());
  return '| ' + out.join(' | ') + ' |';
}

/**
 * 单个块 → Markdown 片段。
 *
 * **渲染态直接复用这个函数**：卡片里显示的就是这段 md 被 <Markdown> 渲染的结果，
 * 所以「编辑器里长什么样」和「正文里存的是什么」不可能对不上。
 */
export function serializeBlock(b: Block): string {
  switch (b.kind) {
    case 'intro':
    case 'quote': {
      const lines = (b.text || '').split('\n');
      const out: string[] = [];
      for (let k = 0; k < lines.length; k++) out.push(lines[k] ? '> ' + lines[k] : '>');
      return out.join('\n');
    }
    case 'heading': {
      const lv = b.level && b.level >= 1 && b.level <= 6 ? b.level : 2;
      return repeatChar('#', lv) + ' ' + (b.text || '');
    }
    case 'list': {
      const items = b.items || [];
      const out: string[] = [];
      for (let k = 0; k < items.length; k++) {
        out.push((b.ordered === false ? '- ' : k + 1 + '. ') + items[k]);
      }
      return out.join('\n');
    }
    case 'code': {
      return '```' + (b.lang || '') + '\n' + (b.text || '') + '\n```';
    }
    case 'image': {
      return '![' + (b.alt || '') + '](/api/v1/images/' + (b.text || '') + ')';
    }
    case 'table': {
      const rows = b.rows || [];
      if (rows.length === 0) return '';
      const out: string[] = [tableRowLine(rows[0])];
      // 分隔行优先用原文（保住 `:---:` 对齐）；只有拿不到原文、或列数已经和
      // 原文对不上（用户加了列）时才现生成左对齐的那一行。
      let sepLine = '';
      if (b.sep) {
        const sepCells = splitTableRow(b.sep);
        if (sepCells.length === rows[0].length) sepLine = b.sep;
      }
      if (!sepLine) {
        const sep: string[] = [];
        for (let k = 0; k < rows[0].length; k++) sep.push('---');
        sepLine = tableRowLine(sep);
      }
      out.push(sepLine);
      for (let k = 1; k < rows.length; k++) out.push(tableRowLine(rows[k]));
      return out.join('\n');
    }
    default:
      return b.text || '';
  }
}

/** 块数组 → Markdown 全文。块之间空一行（空行会被 parseBlocks 当下一个块的边界）。 */
export function serializeBlocks(blocks: Block[]): string {
  const parts: string[] = [];
  for (let k = 0; k < blocks.length; k++) {
    const s = serializeBlock(blocks[k]);
    if (s === '') continue;
    parts.push(s);
  }
  return parts.join('\n\n');
}

/**
 * 块是否是「空块」。
 *
 * 空块不参与序列化：用户点了「+ 章节」又没写字就跑，正文里不该留下一个 `## `。
 * 但对 parseBlocks 的输出调它永远是 false（`## ` 解析出的 heading 文本是空串 ——
 * 那种情况下 text 为空确实该被丢，因为它本来就只是两个井号）。
 */
export function blockIsEmpty(b: Block): boolean {
  if (b.kind === 'list') {
    const items = b.items || [];
    for (let k = 0; k < items.length; k++) if (items[k].trim()) return false;
    return true;
  }
  if (b.kind === 'table') {
    const rows = b.rows || [];
    for (let r = 0; r < rows.length; r++) {
      for (let c = 0; c < rows[r].length; c++) if (rows[r][c].trim()) return false;
    }
    return true;
  }
  return !(b.text || '').trim();
}

/** 新建一个指定类型的空块（工具栏用）。 */
function newBlock(kind: BlockKind): Block {
  if (kind === 'list') {
    return { id: nextBlockId(), kind, text: '', items: ['', '', ''], ordered: true };
  }
  if (kind === 'table') {
    return { id: nextBlockId(), kind, text: '', rows: [['', ''], ['', '']] };
  }
  if (kind === 'heading') {
    return { id: nextBlockId(), kind, text: '', level: 2 };
  }
  return { id: nextBlockId(), kind, text: '' };
}

/** 新建文章的初始文档：只有一个空段落，光标落进去就能写。 */
function blankDocument(): Block[] {
  return [{ id: nextBlockId(), kind: 'para', text: '' }];
}

/** 列表项替换（返回新数组，避免原地改）。 */
function replaceItem(items: string[], idx: number, v: string): string[] {
  const out = items.slice();
  if (idx >= 0 && idx < out.length) out[idx] = v;
  return out;
}

/** 表格单元格替换。 */
function setCell(rows: string[][], r: number, c: number, v: string): string[][] {
  const out: string[][] = [];
  for (let k = 0; k < rows.length; k++) out.push(rows[k].slice());
  if (!out[r]) return rows;
  out[r][c] = v;
  return out;
}

/** 表格加一行（宽度跟随表头）。 */
function addTableRow(rows: string[][]): string[][] {
  const out: string[][] = [];
  for (let k = 0; k < rows.length; k++) out.push(rows[k].slice());
  const width = out.length ? out[0].length : 2;
  const row: string[] = [];
  for (let c = 0; c < width; c++) row.push('');
  out.push(row);
  return out;
}

/** 表格加一列。 */
function addTableCol(rows: string[][]): string[][] {
  const out: string[][] = [];
  for (let k = 0; k < rows.length; k++) out.push(rows[k].concat(['']));
  if (out.length === 0) out.push(['', '']);
  return out;
}

/** 块 id → 下标；找不到返回 -1。 */
function indexOfId(list: Block[], id: string): number {
  for (let k = 0; k < list.length; k++) if (list[k].id === id) return k;
  return -1;
}

/** 两位数补零：01 / 02 … 11。不用 padStart（uuid.ts 同样绕开 ES2017 内置方法）。 */
function pad2(n: number): string {
  return n < 10 ? '0' + n : '' + n;
}

/** 码点计数（与后端 *Runes 语义对齐：一个汉字 / emoji 都算 1）。 */
function charCount(s: string): number {
  return [...s].length;
}

/** 块左上角的小标签文案。para 不挂标签 —— 正文是主体，标签会变成噪音。 */
const BLOCK_TAGS: Record<string, string> = {
  intro: '导语',
  heading: '章节标题',
  list: '列表',
  quote: '引用',
  code: '代码',
  image: '图片',
  table: '表格',
};

// ── 块模型结束 ────────────────────────────────────────────────────────────

/** 源码模式下沿用改造前那套选区插入按钮（正文仍是 md，直接编最快）。 */
const SOURCE_TOOLS: Array<{ label: string; title: string; before: string; after: string; block?: boolean }> = [
  { label: 'H1', title: '一级标题', before: '# ', after: '', block: true },
  { label: 'H2', title: '二级标题', before: '## ', after: '', block: true },
  { label: 'B', title: '加粗', before: '**', after: '**' },
  { label: 'I', title: '斜体', before: '*', after: '*' },
  { label: 'S', title: '删除线', before: '~~', after: '~~' },
  { label: '`', title: '行内代码', before: '`', after: '`' },
  { label: '“', title: '引用', before: '> ', after: '', block: true },
  { label: '•', title: '无序列表', before: '- ', after: '', block: true },
  { label: '1.', title: '有序列表', before: '1. ', after: '', block: true },
  { label: '☑', title: '任务项', before: '- [ ] ', after: '', block: true },
  { label: '—', title: '分隔线', before: '\n---\n', after: '' },
  { label: '表', title: '表格', before: '\n| 列 1 | 列 2 |\n| --- | --- |\n| 内容 | 内容 |\n', after: '' },
  { label: '链', title: '链接', before: '[', after: '](https://)' },
];

/** 工具条按钮（顺序即设计稿顺序；「导语 / 清空」在 JSX 里单独处理）。 */
const BLOCK_TOOLS: Array<{ kind: BlockKind; icon: string; label: string }> = [
  { kind: 'heading', icon: 'H₂', label: '章节' },
  { kind: 'para', icon: 'T', label: '段落' },
  { kind: 'list', icon: '☰', label: '列表' },
  { kind: 'quote', icon: '❞', label: '引用' },
  { kind: 'code', icon: '</>', label: '代码' },
  { kind: 'image', icon: '🖼', label: '图片' },
  { kind: 'table', icon: '▦', label: '表格' },
];

/** 空块的占位文案。 */
function placeholderOf(kind: BlockKind): string {
  if (kind === 'intro') return '在这里书写你的想法，用工具栏或块下拉直接新增导语、章节、引用与代码。';
  if (kind === 'heading') return '章节标题';
  if (kind === 'quote') return '引用';
  if (kind === 'code') return '代码';
  return '正文段落';
}

interface AutoTextareaProps {
  value: string;
  onChange: (v: string) => void;
  placeholder?: string;
  className?: string;
  maxLength?: number;
  onBlur?: () => void;
  /** 挂载后立即聚焦（点卡片进编辑态时用）。只认首次挂载，不会每次输入抢焦点。 */
  focus?: boolean;
}

/**
 * 自动高度的 textarea：块内容多长，输入框就多高（超过卡片上限才出内部滚动条）。
 *
 * 高度**必须跟着宽度重算**：`.blk-input` 是 `overflow:hidden`，「多高」= 上一次
 * 量出来的 scrollHeight。竖屏写一段长文再转横屏，折行变少、实际需要的行数变少
 * 但量大时相反（变窄 → 行数变多），不重算就会把多出来的行直接裁掉、字看不见。
 * 所以除了 value 变化，窗口 resize 与 orientationchange 也要重新量一次。
 *
 * 不用 ResizeObserver：它没进禁用清单，但项目对老内核（iOS 11 / X5）的取向是
 * 不依赖观察者 API，resize + orientationchange 这两个事件足够覆盖转屏与拉窗口。
 */
function AutoTextarea({ value, onChange, placeholder, className, maxLength, onBlur, focus }: AutoTextareaProps) {
  const ref = useRef<HTMLTextAreaElement | null>(null);

  /** 重新按内容量一次高度。只读 ref，所以引用是稳定的，可以反复注册/注销。 */
  const fit = useCallback(() => {
    const el = ref.current;
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = String(el.scrollHeight) + 'px';
  }, []);

  // 内容变化 → 重量。
  useEffect(() => {
    fit();
  }, [value, fit]);

  // 宽度变化 → 重量。装一次、卸一次，不随每次输入重装。
  useEffect(() => {
    window.addEventListener('resize', fit);
    window.addEventListener('orientationchange', fit);
    return () => {
      window.removeEventListener('resize', fit);
      window.removeEventListener('orientationchange', fit);
    };
  }, [fit]);

  useEffect(() => {
    if (!focus) return;
    const el = ref.current;
    if (!el) return;
    el.focus();
    // 光标放末尾：点击卡片进来通常是要续写，放开头反而要再按一次 End。
    try {
      el.setSelectionRange(el.value.length, el.value.length);
    } catch (err) {
      // 个别内核在元素还没完成布局时会抛，忽略即可（不影响输入）。
      void err;
    }
    // 只在挂载时跑一次：focus 是常量，之后输入不该再抢一次焦点。
  }, []);

  return (
    <textarea
      ref={ref}
      className={className}
      rows={1}
      value={value}
      maxLength={maxLength}
      placeholder={placeholder}
      onChange={(e) => onChange(e.target.value)}
      onBlur={onBlur}
    />
  );
}

interface BlockCardProps {
  block: Block;
  /** 是否处于编辑态。 */
  active: boolean;
  /** 右上角操作菜单是否展开。 */
  menuOpen: boolean;
  onChange: (id: string, patch: Partial<Block>) => void;
  onActivate: (id: string) => void;
  onDeactivate: (id: string) => void;
  onMove: (id: string, dir: number) => void;
  onRemove: (id: string) => void;
  onToggleMenu: (id: string) => void;
}

/**
 * 单块卡片：渲染态 ↔ 编辑态。
 *
 * memo 掉：正文可能有上百块，敲一个字不该让另外九十九块重跑一遍 Markdown 解析。
 * 上层所有回调都是 useCallback([]) 的稳定引用，块对象也只在被改时才换新对象，
 * 所以默认的浅比较就够了。
 */
const BlockCard = memo(function BlockCard(props: BlockCardProps) {
  const b = props.block;
  const tag = BLOCK_TAGS[b.kind] || '';
  const editing = props.active && b.kind !== 'image';
  const fragment = serializeBlock(b);

  /** 失焦：空块留在编辑态（否则刚点「+ 章节」还没写字，光标就跑了）。 */
  const blur = () => {
    if (!blockIsEmpty(b)) props.onDeactivate(b.id);
  };

  let body: ReactNode;

  if (b.kind === 'list') {
    const items = b.items || [];
    body = (
      <div className="blk-items">
        {items.map((it, k) => (
          <div
            className="blk-li"
            key={k}
            onClick={editing ? undefined : () => props.onActivate(b.id)}
          >
            <span className="blk-li-no">{b.ordered === false ? '·' : pad2(k + 1) + '.'}</span>
            {editing ? (
              <AutoTextarea
                className="blk-input blk-li-input"
                value={it}
                focus={k === 0}
                placeholder="列表项"
                onChange={(v) => props.onChange(b.id, { items: replaceItem(items, k, v) })}
                onBlur={blur}
              />
            ) : (
              <div className="blk-li-body">
                {it.trim() ? <Markdown source={it} /> : <span className="blk-ph">列表项</span>}
              </div>
            )}
            {editing && items.length > 1 && (
              <button
                type="button"
                className="blk-li-del"
                title="删除这一项"
                aria-label="删除这一项"
                onClick={() => props.onChange(b.id, { items: items.filter((_, j) => j !== k) })}
              >
                ✕
              </button>
            )}
          </div>
        ))}
        <button
          type="button"
          className="blk-li-add"
          onClick={() => {
            props.onActivate(b.id);
            props.onChange(b.id, { items: items.concat(['']) });
          }}
        >
          + 添加列表项
        </button>
      </div>
    );
  } else if (b.kind === 'table') {
    const rows = b.rows && b.rows.length ? b.rows : [['', ''], ['', '']];
    body = editing ? (
      <div className="blk-grid">
        {rows.map((row, ri) => (
          <div className="blk-trow" key={ri}>
            {row.map((cell, ci) => (
              <input
                key={ci}
                className={`blk-tcell${ri === 0 ? ' is-head' : ''}`}
                value={cell}
                placeholder={ri === 0 ? '表头' : ''}
                onChange={(e) => props.onChange(b.id, { rows: setCell(rows, ri, ci, e.target.value) })}
              />
            ))}
          </div>
        ))}
        <div className="blk-grid-actions">
          <button type="button" className="blk-li-add" onClick={() => props.onChange(b.id, { rows: addTableRow(rows) })}>
            + 行
          </button>
          <button type="button" className="blk-li-add" onClick={() => props.onChange(b.id, { rows: addTableCol(rows) })}>
            + 列
          </button>
        </div>
      </div>
    ) : (
      <div className="blk-render" onClick={() => props.onActivate(b.id)}>
        <Markdown source={fragment} />
      </div>
    );
  } else if (b.kind === 'image') {
    // 图片块没有「编辑态」：它本身就是一张图，能改的只有位置（⋮ 菜单）。
    body = (
      <div className="blk-render blk-render--image">
        <Markdown source={fragment} />
      </div>
    );
  } else if (editing) {
    body = (
      <AutoTextarea
        className={b.kind === 'code' ? 'blk-input blk-input--code' : 'blk-input'}
        value={b.text}
        focus
        placeholder={placeholderOf(b.kind)}
        onChange={(v) => props.onChange(b.id, { text: v })}
        onBlur={blur}
      />
    );
  } else {
    body = (
      <div className="blk-render" onClick={() => props.onActivate(b.id)}>
        {b.text.trim() ? <Markdown source={fragment} /> : <span className="blk-ph">{placeholderOf(b.kind)}</span>}
      </div>
    );
  }

  return (
    <div className={`blk blk--${b.kind}${props.active ? ' is-active' : ''}`}>
      <div className="blk-head">
        {tag ? (
          <span className="blk-tag">
            {tag}
            {b.kind === 'code' && b.lang ? ' · ' + b.lang : ''}
          </span>
        ) : (
          <span className="blk-tag blk-tag--ghost" aria-hidden="true" />
        )}
        <button type="button" className="blk-menu-btn" title="块操作" aria-label="块操作" onClick={() => props.onToggleMenu(b.id)}>
          ⋮
        </button>
      </div>
      {props.menuOpen && (
        <div className="blk-menu">
          <button type="button" className="blk-menu-item" onClick={() => props.onMove(b.id, -1)}>
            上移
          </button>
          <button type="button" className="blk-menu-item" onClick={() => props.onMove(b.id, 1)}>
            下移
          </button>
          <button
            type="button"
            className="blk-menu-item blk-menu-item--danger"
            onClick={() => props.onRemove(b.id)}
          >
            删除
          </button>
        </div>
      )}
      {body}
    </div>
  );
});

export default function ArticleEditPage() {
  const nav = useSubNav();
  const editingId = nav.current?.params?.article_id || '';
  const [id, setId] = useState(editingId);
  const [title, setTitle] = useState('');
  const [summary, setSummary] = useState('');
  const [cover, setCover] = useState('');
  const [blocks, setBlocks] = useState<Block[]>(() => blankDocument());
  /** 源码态的正文字（块编辑态下正文由 blocks 派生，不用这份）。 */
  const [sourceText, setSourceText] = useState('');
  const [mode, setMode] = useState<'block' | 'source'>('block');
  /** 源码态在窄屏上的「编辑 / 预览」切换（宽屏是分屏，两个都显示）。 */
  const [tab, setTab] = useState<'write' | 'preview'>('write');
  const [activeId, setActiveId] = useState('');
  const [menuId, setMenuId] = useState('');
  const [showSettings, setShowSettings] = useState(false);
  const [status, setStatus] = useState('');
  const [loading, setLoading] = useState(!!editingId);
  const [saving, setSaving] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [error, setError] = useState('');
  const [leave, setLeave] = useState(false);
  const [clearAsk, setClearAsk] = useState(false);
  const taRef = useRef<HTMLTextAreaElement | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const coverRef = useRef<HTMLInputElement | null>(null);
  /** 当前块的镜像：让所有块操作回调保持 [] 依赖（否则 BlockCard 的 memo 全白做）。 */
  const activeIdRef = useRef('');
  const blocksRef = useRef<Block[]>(blocks);

  useEffect(() => {
    activeIdRef.current = activeId;
  }, [activeId]);

  useEffect(() => {
    blocksRef.current = blocks;
  }, [blocks]);

  useEffect(() => {
    if (!editingId) return;
    let alive = true;
    api<{ article: ArticleView }>(`/articles/${encodeURIComponent(editingId)}`)
      .then((data) => {
        if (!alive) return;
        const a = data.article;
        const md = a.body || '';
        setTitle(a.title);
        setSummary(a.summary);
        setCover(a.cover_blob || '');
        setStatus(a.status);
        setSourceText(md);
        const parsed = parseBlocks(md);
        setBlocks(parsed.length ? parsed : blankDocument());
      })
      .catch((err) => alive && setError(err instanceof Error ? err.message : String(err)))
      .finally(() => alive && setLoading(false));
    return () => {
      alive = false;
    };
  }, [editingId]);

  /**
   * 最终要提交的正文。
   *
   * 块编辑态从 blocks 派生（空块不参与），源码态直接用文本 —— 两条路都落在同一个
   * Markdown 字符串上，接口那一侧完全不用区分编辑器长什么样。
   */
  const contentMd = useMemo(() => {
    if (mode === 'source') return sourceText;
    const kept: Block[] = [];
    for (let k = 0; k < blocks.length; k++) if (!blockIsEmpty(blocks[k])) kept.push(blocks[k]);
    return serializeBlocks(kept);
  }, [mode, sourceText, blocks]);

  const patchBlock = useCallback((bid: string, patch: Partial<Block>) => {
    setBlocks((prev) => prev.map((b) => (b.id === bid ? { ...b, ...patch } : b)));
  }, []);

  const activate = useCallback((bid: string) => {
    setActiveId(bid);
    setMenuId('');
  }, []);

  const deactivate = useCallback((bid: string) => {
    setActiveId((cur) => (cur === bid ? '' : cur));
  }, []);

  const toggleMenu = useCallback((bid: string) => {
    setMenuId((cur) => (cur === bid ? '' : bid));
  }, []);

  const moveBlock = useCallback((bid: string, dir: number) => {
    setBlocks((prev) => {
      const idx = indexOfId(prev, bid);
      if (idx < 0) return prev;
      const to = idx + dir;
      if (to < 0 || to >= prev.length) return prev;
      const next = prev.slice();
      const moved = next.splice(idx, 1)[0];
      next.splice(to, 0, moved);
      return next;
    });
    setMenuId('');
  }, []);

  const removeBlock = useCallback((bid: string) => {
    setBlocks((prev) => {
      const next = prev.filter((b) => b.id !== bid);
      // 删空了就补一个空段落，用户不至于面对一片没有可点区域的空白。
      return next.length ? next : blankDocument();
    });
    setActiveId((cur) => (cur === bid ? '' : cur));
    setMenuId('');
  }, []);

  /** 在 afterId 之后插入；afterId 为空或已不存在则追加到末尾。 */
  const insertBlockAfter = useCallback((afterId: string, nb: Block) => {
    setBlocks((prev) => {
      const idx = afterId ? indexOfId(prev, afterId) : -1;
      const next = prev.slice();
      next.splice(idx >= 0 ? idx + 1 : next.length, 0, nb);
      return next;
    });
    setActiveId(nb.id);
    setMenuId('');
  }, []);

  /** 导语：只在文档最前面有一块；已经有了就聚焦它，不重复插入。 */
  const insertIntro = useCallback(() => {
    const cur = blocksRef.current;
    for (let k = 0; k < cur.length; k++) {
      if (cur[k].kind === 'intro') {
        setActiveId(cur[k].id);
        setMenuId('');
        return;
      }
    }
    const nb = newBlock('intro');
    setBlocks((prev) => [nb].concat(prev));
    setActiveId(nb.id);
    setMenuId('');
  }, []);

  const handleTool = useCallback(
    (kind: BlockKind) => {
      if (kind === 'image') {
        fileRef.current?.click();
        return;
      }
      insertBlockAfter(activeIdRef.current, newBlock(kind));
    },
    [insertBlockAfter],
  );

  /** 底部虚线按钮：在文末追加一个章节。 */
  const appendChapter = useCallback(() => {
    insertBlockAfter('', newBlock('heading'));
  }, [insertBlockAfter]);

  const toBlockMode = useCallback(() => {
    const parsed = parseBlocks(sourceText);
    setBlocks(parsed.length ? parsed : blankDocument());
    setMode('block');
    setActiveId('');
    setMenuId('');
  }, [sourceText]);

  const toSourceMode = useCallback(() => {
    setSourceText(contentMd);
    setMode('source');
    setActiveId('');
    setMenuId('');
  }, [contentMd]);

  const clearAll = useCallback(() => {
    setClearAsk(false);
    const doc = blankDocument();
    setBlocks(doc);
    setSourceText('');
    setActiveId(doc[0].id);
    setMenuId('');
  }, []);

  /** 点菜单以外的地方就把 ⋮ 菜单收起来（不用遮罩层：祖先有 transform 时 fixed 会跑偏）。 */
  useEffect(() => {
    if (!menuId) return;
    const onDown = (e: MouseEvent) => {
      const el = e.target as HTMLElement | null;
      if (el && typeof el.closest === 'function') {
        if (el.closest('.blk-menu') || el.closest('.blk-menu-btn')) return;
      }
      setMenuId('');
    };
    document.addEventListener('mousedown', onDown, true);
    return () => document.removeEventListener('mousedown', onDown, true);
  }, [menuId]);

  /** 在光标处插入一段文本；选中了内容时用它包裹选区（加粗/斜体等）。仅源码模式用。 */
  const insert = useCallback((before: string, after: string, block?: boolean) => {
    const ta = taRef.current;
    if (!ta) {
      setSourceText((b) => b + before + after);
      return;
    }
    const start = ta.selectionStart ?? ta.value.length;
    const end = ta.selectionEnd ?? start;
    const selected = ta.value.slice(start, end);
    let prefix = before;
    // 块级语法要求前面是行首：不在行首就补一个换行，免得 `##` 变成正文里的两撇。
    if (block && start > 0 && ta.value[start - 1] !== '\n') {
      prefix = '\n' + before;
    }
    const next = ta.value.slice(0, start) + prefix + selected + after + ta.value.slice(end);
    setSourceText(next);
    // 光标放回「包住的内容之后」，连续输入不会越写越乱。
    const caret = start + prefix.length + selected.length + after.length;
    requestAnimationFrame(() => {
      ta.focus();
      ta.setSelectionRange(caret, caret);
    });
  }, []);

  /** 压缩 + 上传，返回 blob_id。正文图与封面共用（只是压缩参数不同）。 */
  async function uploadPickedImage(file: File, opts: CompressOptions): Promise<string> {
    const compressed = await compressImage(file, opts);
    const res = await uploadArticleImage(compressed.blob);
    const blobId = res.blob_id;
    if (!blobId) throw new Error('图片上传失败：服务端没有返回图片标识');
    return blobId;
  }

  /** 工具栏「图片」：传完插一个 image 块；第一张图顺手当封面（沿用改造前行为）。 */
  async function pickBlockImage(file: File) {
    const targetId = activeIdRef.current;
    setUploading(true);
    setError('');
    try {
      const blobId = await uploadPickedImage(file, CHAT_IMAGE_OPTIONS);
      const nb = newBlock('image');
      nb.text = blobId;
      insertBlockAfter(targetId, nb);
      if (!cover) setCover(blobId);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setUploading(false);
    }
  }

  /** 源码模式「图」按钮：插一段 md 到光标处。 */
  async function pickSourceImage(file: File) {
    setUploading(true);
    setError('');
    try {
      const blobId = await uploadPickedImage(file, CHAT_IMAGE_OPTIONS);
      insert(`\n![](/api/v1/images/${blobId})\n`, '');
      if (!cover) setCover(blobId);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setUploading(false);
    }
  }

  /** 文章设置里的封面选择。 */
  async function pickCover(file: File) {
    setUploading(true);
    setError('');
    try {
      const blobId = await uploadPickedImage(file, COVER_IMAGE_OPTIONS);
      setCover(blobId);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setUploading(false);
    }
  }

  async function save(publish: boolean) {
    if (saving) return;
    const t = title.trim();
    if (!t) {
      setError('标题不能为空');
      return;
    }
    const body = contentMd;
    if (!body.trim()) {
      setError('正文不能为空');
      return;
    }
    if (body.length > MAX_BODY) {
      setError('正文超出 10 万字上限，请精简后再保存');
      return;
    }
    setSaving(true);
    setError('');
    try {
      const payload = {
        title: t,
        summary: summary.trim(),
        body,
        cover_blob: cover,
        publish,
        blob_ids: blobIdsOf(body),
      };
      if (id) {
        await api(`/articles/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(payload) });
      } else {
        const res = await api<{ article_id: string; status: string }>('/articles', {
          method: 'POST',
          body: JSON.stringify(payload),
        });
        setId(res.article_id);
      }
      // 存完直接进阅读页：作者要立刻看到「别人会看到什么」。
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  const dirty = !!(title.trim() || contentMd.trim());

  if (loading) {
    return (
      <SubPage title="写文章" onBack={() => nav.pop()}>
        <div className="art-empty">正在加载…</div>
      </SubPage>
    );
  }

  // 「块编辑 / 源码」切换：两种模式都放，随时能跳回去看一眼源文。
  const modeSeg = (
    <div className="art-seg">
      <button type="button" className={mode === 'block' ? 'is-on' : ''} onClick={toBlockMode}>
        块编辑
      </button>
      <button type="button" className={mode === 'source' ? 'is-on' : ''} onClick={toSourceMode}>
        源码
      </button>
    </div>
  );

  // 章节序号：按 heading 块在文档中的出现次序现算，删掉中间一节自动重排。
  let chapterNo = 0;

  return (
    <SubPage
      title={id ? '编辑文章' : '写文章'}
      onBack={() => (dirty ? setLeave(true) : nav.pop())}
      right={
        <div className="art-save-group">
          <button type="button" className="sub-action" disabled={saving} onClick={() => void save(false)}>
            存草稿
          </button>
          <button type="button" className="sub-action art-publish" disabled={saving} onClick={() => void save(true)}>
            {saving ? '保存中' : '发布'}
          </button>
        </div>
      }
    >
      {error && <div className="form-error">{error}</div>}
      {status === 'taken_down' && (
        <div className="art-notice">这篇文章已被下架。修改后点「发布」会重新提交，但仍需管理员恢复。</div>
      )}

      <div className="blk-title-row">
        <span className="blk-title-label">标题</span>
        <div className="blk-title-box">
          <input
            className="art-input art-input--title"
            placeholder="新建无标题文章"
            maxLength={MAX_TITLE}
            value={title}
            onChange={(e) => setTitle(e.target.value)}
          />
          <span className="blk-title-count">
            {charCount(title)}/{MAX_TITLE}
          </span>
        </div>
      </div>

      {mode === 'block' ? (
        <div className="blk-tools-wrap">
          {/* 工具条本身横向滚动（手机上一排按钮换行会把正文压出屏幕），
              模式切换钉在它右侧不跟着滚 —— 否则手机上「源码」永远在屏幕外。 */}
          <div className="blk-tools-bar">
            {BLOCK_TOOLS.map((t) => (
              <button
                key={t.kind}
                type="button"
                className="blk-tool"
                data-kind={t.kind}
                title={'插入' + t.label}
                disabled={uploading && t.kind === 'image'}
                onClick={() => handleTool(t.kind)}
              >
                <span className="blk-tool-icon">{t.icon}</span>
                <span className="blk-tool-label">{t.label}</span>
              </button>
            ))}
            <button type="button" className="blk-tool" data-kind="intro" title="在开头插入导语" onClick={insertIntro}>
              <span className="blk-tool-icon">💬</span>
              <span className="blk-tool-label">导语</span>
            </button>
            <button
              type="button"
              className="blk-tool blk-tool--danger"
              title="清空正文"
              onClick={() => setClearAsk(true)}
            >
              <span className="blk-tool-label">清空</span>
            </button>
          </div>
          {modeSeg}
        </div>
      ) : (
        <div className="art-toolbar">
          {SOURCE_TOOLS.map((t) => (
            <button
              key={t.label}
              type="button"
              className="art-tool"
              title={t.title}
              onClick={() => insert(t.before, t.after, t.block)}
            >
              {t.label}
            </button>
          ))}
          {/* 源码态也要能插图：改造前这里就有「图」按钮，不能因为换了工具条就弄丢。 */}
          <button
            type="button"
            className="art-tool"
            title="插入图片"
            disabled={uploading}
            onClick={() => fileRef.current?.click()}
          >
            {uploading ? '上传中' : '图'}
          </button>
          <span className="blk-tool-spacer" />
          {modeSeg}
        </div>
      )}

      <input
        ref={fileRef}
        type="file"
        accept="image/*"
        className="art-file"
        onChange={(e) => {
          const f = e.target.files && e.target.files[0];
          e.target.value = '';
          if (!f) return;
          if (mode === 'source') void pickSourceImage(f);
          else void pickBlockImage(f);
        }}
      />

      <button type="button" className="blk-settings-toggle" onClick={() => setShowSettings((v) => !v)}>
        <span>文章设置</span>
        <span className="blk-settings-hint">{showSettings ? '收起' : '摘要 · 封面'}</span>
      </button>
      {showSettings && (
        <div className="blk-settings">
          <input
            className="art-input art-input--summary"
            placeholder="摘要（选填，列表里显示两句；不填自动取正文开头）"
            maxLength={MAX_SUMMARY}
            value={summary}
            onChange={(e) => setSummary(e.target.value)}
          />
          <div className="blk-cover">
            <div className="blk-cover-preview">
              {cover ? (
                <ImageMessage blobId={cover} />
              ) : (
                <span className="blk-cover-empty">还没有封面（插入的第一张图会自动当封面）</span>
              )}
            </div>
            <div className="blk-cover-actions">
              <button type="button" className="btn-ghost" disabled={uploading} onClick={() => coverRef.current?.click()}>
                {uploading ? '上传中' : cover ? '更换封面' : '选择封面'}
              </button>
              {cover && (
                <button type="button" className="btn-ghost" onClick={() => setCover('')}>
                  移除
                </button>
              )}
            </div>
            <input
              ref={coverRef}
              type="file"
              accept="image/*"
              className="art-file"
              onChange={(e) => {
                const f = e.target.files && e.target.files[0];
                e.target.value = '';
                if (f) void pickCover(f);
              }}
            />
          </div>
        </div>
      )}

      {mode === 'block' ? (
        <div className="blk-page">
          <div className="blk-list">
            {blocks.map((b) => {
              const no = b.kind === 'heading' ? ++chapterNo : 0;
              return (
                <Fragment key={b.id}>
                  {no > 0 && (
                    <div className="blk-sep">
                      <span className="blk-sep-label">章节 {pad2(no)}</span>
                      <span className="blk-sep-line" />
                    </div>
                  )}
                  <BlockCard
                    block={b}
                    active={b.id === activeId}
                    menuOpen={b.id === menuId}
                    onChange={patchBlock}
                    onActivate={activate}
                    onDeactivate={deactivate}
                    onMove={moveBlock}
                    onRemove={removeBlock}
                    onToggleMenu={toggleMenu}
                  />
                </Fragment>
              );
            })}
          </div>
          <div className="blk-add-row">
            <button type="button" className="blk-add" onClick={appendChapter}>
              <span className="blk-add-icon">H₂</span>
              <span>章节</span>
            </button>
          </div>
        </div>
      ) : (
        <div className="blk-page">
          <div className="blk-src-bar">
            <div className="art-seg">
              <button type="button" className={tab === 'write' ? 'is-on' : ''} onClick={() => setTab('write')}>
                编辑
              </button>
              <button type="button" className={tab === 'preview' ? 'is-on' : ''} onClick={() => setTab('preview')}>
                预览
              </button>
            </div>
          </div>
          <div className="art-editor">
            <textarea
              ref={taRef}
              className={`art-textarea ${tab === 'preview' ? 'is-hidden-sm' : ''}`}
              placeholder={'开始写吧。支持 Markdown：\n\n# 标题\n**加粗**  *斜体*  ~~删除线~~  `代码`\n> 引用\n- 列表\n1. 有序列表\n| 表格 | 也行 |'}
              value={sourceText}
              maxLength={MAX_BODY}
              onChange={(e) => setSourceText(e.target.value)}
            />
            <div className={`art-preview ${tab === 'write' ? 'is-hidden-sm' : ''}`}>
              {sourceText.trim() ? (
                <Markdown source={sourceText} className="art-body" />
              ) : (
                <div className="art-empty">预览会在这里出现</div>
              )}
            </div>
          </div>
        </div>
      )}

      <div className="art-count">
        {contentMd.length} / {MAX_BODY}
      </div>

      {leave && (
        <ConfirmDialog
          open
          title="放弃编辑"
          message="还有没保存的内容，确定离开吗？"
          confirmText="离开"
          danger
          onCancel={() => setLeave(false)}
          onConfirm={() => {
            setLeave(false);
            nav.pop();
          }}
        />
      )}

      {clearAsk && (
        <ConfirmDialog
          open
          title="清空正文"
          message="正文所有块都会被删除，且无法撤销。确定清空吗？"
          confirmText="清空"
          danger
          onCancel={() => setClearAsk(false)}
          onConfirm={clearAll}
        />
      )}
    </SubPage>
  );
}
