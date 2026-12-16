// React Flow 画布封装：受控 nodes/edges + 连线/点选/删除回调。
import { memo } from 'react';
import { ReactFlow, Background, Controls, MiniMap, ConnectionLineType, MarkerType } from '@xyflow/react';
import type { Connection, Edge, NodeChange, EdgeChange, NodeMouseHandler, EdgeMouseHandler, OnNodeDrag } from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import './flow.css';
import FlowNode from './FlowNode';
import type { FlowNodeType, FlowEdgeType } from './types';
import { useTheme } from '../../lib/theme';

const nodeTypes = { flow: FlowNode };

export type FlowCanvasProps = {
  nodes: FlowNodeType[];
  edges: FlowEdgeType[];
  onNodesChange: (changes: NodeChange<FlowNodeType>[]) => void;
  onEdgesChange: (changes: EdgeChange<FlowEdgeType>[]) => void;
  onConnect: (connection: Connection) => void;
  onNodeClick: NodeMouseHandler<FlowNodeType>;
  onEdgeClick: EdgeMouseHandler<FlowEdgeType>;
  onPaneClick: () => void;
  onNodesDelete: (nodes: FlowNodeType[]) => void;
  onEdgesDelete: (edges: FlowEdgeType[]) => void;
  isValidConnection: (connection: Connection | Edge) => boolean;
  onNodeDragStop: OnNodeDrag<FlowNodeType>;
};

function FlowCanvasInner(props: FlowCanvasProps) {
  const dark = useTheme() === 'dark';
  return (
    <ReactFlow
      nodes={props.nodes}
      edges={props.edges}
      nodeTypes={nodeTypes}
      onNodesChange={props.onNodesChange}
      onEdgesChange={props.onEdgesChange}
      onConnect={props.onConnect}
      onNodeClick={props.onNodeClick}
      onEdgeClick={props.onEdgeClick}
      onPaneClick={props.onPaneClick}
      onNodesDelete={props.onNodesDelete}
      onEdgesDelete={props.onEdgesDelete}
      isValidConnection={props.isValidConnection}
      onNodeDragStop={props.onNodeDragStop}
      defaultEdgeOptions={{ type: 'smoothstep', markerEnd: { type: MarkerType.ArrowClosed } }}
      connectionLineType={ConnectionLineType.SmoothStep}
      deleteKeyCode={['Backspace', 'Delete']}
      fitView
      minZoom={0.2}
      proOptions={{ hideAttribution: false }}
    >
      <Background gap={18} color={dark ? '#22334f' : '#c9d5e6'} />
      <Controls />
      <MiniMap
        pannable
        zoomable
        nodeColor={dark ? '#334155' : '#9aaac0'}
        maskColor={dark ? 'rgba(15,23,42,0.7)' : 'rgba(15,23,42,0.10)'}
      />
    </ReactFlow>
  );
}

export default memo(FlowCanvasInner);
