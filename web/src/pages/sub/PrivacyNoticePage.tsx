// 隐私说明页：v1.2 隐私性质变更告知。下列表述为已定稿文案，必须逐字保留，不可改写。
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';

export default function PrivacyNoticePage() {
  const nav = useSubNav();
  return (
    <SubPage title="隐私说明" onBack={nav.pop}>
      <div className="notice-doc">
        <p>
          自 v1.2 起，为了支持敏感词过滤、违规内容治理与合规审计，服务端需要能够检查消息内容。
        </p>
        <ul>
          <li>服务器现在能读到消息内容。</li>
          <li>这是产品定位决定的 trade-off，不是技术妥协。</li>
        </ul>
        <p>
          这意味着：你的消息在传输与存储过程中，服务端可以对其进行处理（包括敏感词替换与合规留存）。
          我们不会将消息内容用于广告投放或对外分享，但仍建议你不要在聊天中发送高度敏感的个人机密信息。
        </p>
        <p>
          如果你不希望内容被服务端读取，请在使用前慎重评估，或改用端到端加密的通讯工具。
        </p>
      </div>
    </SubPage>
  );
}
