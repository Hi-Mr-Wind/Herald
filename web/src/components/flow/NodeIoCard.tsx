// 节点「输入 → 输出」卡片：参数面板与帮助图鉴共用（文案来自 content.ts 的 NODE_IO，
// 输出形状以 internal/flow/node.go 为准）。
import './flow.css';
import { nodeGuideByType, nodeIoByType } from './content';

export type NodeIoCardProps = {
  nodeType: string;
  /** 紧凑模式（图鉴折叠体内用，去掉外框标题）。 */
  compact?: boolean;
};

export default function NodeIoCard({ nodeType, compact }: NodeIoCardProps) {
  const io = nodeIoByType[nodeType];
  const g = nodeGuideByType[nodeType];
  if (!io) return null;
  return (
    <div className={`io-card${compact ? ' compact' : ''}`}>
      <div className="io-title">
        输入 <span aria-hidden>→</span> 输出
        {g && <span className="io-type">{g.type}</span>}
      </div>
      <div className="io-row">
        <span className="io-k">输入</span>
        <span className="io-v">{io.input}</span>
      </div>
      <div className="io-row">
        <span className="io-k">输出</span>
        <span className="io-v">{io.output}</span>
      </div>
      {io.outJson && <pre className="io-json">{io.outJson}</pre>}
      <div className="io-row">
        <span className="io-k">下游引用</span>
        <span className="io-v">{io.ref}</span>
      </div>
    </div>
  );
}
