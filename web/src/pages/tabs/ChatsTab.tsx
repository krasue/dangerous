// 会话列表页（微信「微信」Tab）。好友/消息后端尚未接入，先渲染微信风格空态；
// 列表项样式（.cell / .avatar / .badge / .time / .preview）已备好，数据接入即可用。

export default function ChatsTab() {
  return (
    <div className="empty">
      <div className="empty-icon" aria-hidden="true">
        <svg width="46" height="46" viewBox="0 0 24 24" fill="currentColor">
          <path d="M12 2C6.5 2 2 6.1 2 11.2c0 2.7 1.3 5.1 3.4 6.8l-.5 2c-.2.8.7 1.4 1.4 1l2.3-1.2c1 .3 2 .4 3.1.4 5.5 0 10-4.1 10-9.2S17.5 2 12 2z" />
        </svg>
      </div>
      <div className="big">暂无会话</div>
      <div>去「通讯录」添加好友后，开始聊天</div>
    </div>
  );
}
