// 搜索框组件：受控输入 + 回车 / 提交触发 onSubmit；用于搜索用户、词库等场景。
import type { FormEvent } from 'react';

export interface SearchBoxProps {
  value: string;
  onChange: (v: string) => void;
  onSubmit?: (v: string) => void;
  placeholder?: string;
}

export function SearchBox({ value, onChange, onSubmit, placeholder }: SearchBoxProps) {
  function submit(e: FormEvent) {
    e.preventDefault();
    onSubmit?.(value);
  }
  return (
    <form className="search-box" onSubmit={submit}>
      <span className="search-icon" aria-hidden="true">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round">
          <circle cx="11" cy="11" r="7" />
          <path d="M21 21l-4.5-4.5" />
        </svg>
      </span>
      <input
        className="search-input"
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder ?? '搜索'}
        autoComplete="off"
        enterKeyHint="search"
      />
    </form>
  );
}
