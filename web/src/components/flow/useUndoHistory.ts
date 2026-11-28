// useUndoHistory：工作流画布的撤销/重做（快照 diff + 防抖，统一捕获全部变更源）。
//
// 原理：nodes/edges 每次变化后与最近一次"已记账"快照比对；不同则把**变更前**的
// 快照挂起，安静 500ms 后并入撤销栈（连续拖拽/批量改动合并为一步）。
// undo/redo 恢复快照时同步 lastCommitted，避免"恢复动作"本身再入栈。
import { useCallback, useEffect, useRef, useState } from 'react';
import type { FlowNodeType, FlowEdgeType } from './types';

export interface UndoApi {
  undo: () => void;
  redo: () => void;
  canUndo: boolean;
  canRedo: boolean;
}

interface Snap {
  nodes: FlowNodeType[];
  edges: FlowEdgeType[];
  key: string;
}

const MAX_STACK = 100;
const QUIET_MS = 500;

function snapOf(nodes: FlowNodeType[], edges: FlowEdgeType[]): Snap {
  const key = JSON.stringify({ nodes, edges });
  const copy = JSON.parse(key) as { nodes: FlowNodeType[]; edges: FlowEdgeType[] };
  return { nodes: copy.nodes, edges: copy.edges, key };
}

export function useUndoHistory(
  nodes: FlowNodeType[],
  edges: FlowEdgeType[],
  setNodes: (n: FlowNodeType[]) => void,
  setEdges: (e: FlowEdgeType[]) => void,
): UndoApi {
  const undoStack = useRef<Snap[]>([]);
  const redoStack = useRef<Snap[]>([]);
  const lastCommitted = useRef<Snap | null>(null);
  const pending = useRef<Snap | null>(null); // 变更前快照（待并入撤销栈）
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const [, forceRender] = useState(0);
  const bump = () => forceRender((x) => x + 1);

  // 初始快照（首次渲染即为基准）。
  if (lastCommitted.current === null) {
    lastCommitted.current = snapOf(nodes, edges);
  }

  useEffect(() => {
    const cur = snapOf(nodes, edges);
    if (cur.key === lastCommitted.current?.key) return;
    if (pending.current === null) {
      pending.current = lastCommitted.current; // 记变更前状态
    }
    if (timer.current) clearTimeout(timer.current);
    timer.current = setTimeout(() => {
      if (pending.current) {
        undoStack.current.push(pending.current);
        if (undoStack.current.length > MAX_STACK) undoStack.current.shift();
        pending.current = null;
        redoStack.current = []; // 新动作作废重做分支
      }
      lastCommitted.current = cur;
      bump();
    }, QUIET_MS);
    return () => {
      if (timer.current) clearTimeout(timer.current);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [nodes, edges]);

  const restore = (s: Snap) => {
    if (timer.current) clearTimeout(timer.current);
    pending.current = null;
    lastCommitted.current = s;
    setNodes(s.nodes);
    setEdges(s.edges);
    bump();
  };

  const undo = useCallback(() => {
    if (timer.current) clearTimeout(timer.current);
    if (pending.current) {
      // 防抖窗口内的未记账改动：连同当前状态一起压栈，保证能回到每一步。
      undoStack.current.push(pending.current);
      pending.current = null;
    }
    const prev = undoStack.current.pop();
    if (!prev) return;
    redoStack.current.push(snapOf(nodes, edges));
    restore(prev);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [nodes, edges]);

  const redo = useCallback(() => {
    const next = redoStack.current.pop();
    if (!next) return;
    undoStack.current.push(snapOf(nodes, edges));
    restore(next);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [nodes, edges]);

  // 键盘：Ctrl/Cmd+Z 撤销；Ctrl/Cmd+Shift+Z 或 Ctrl+Y 重做。
  // 输入框/文本域内不拦截（保留原生文本撤销）。
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null;
      if (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.isContentEditable)) {
        return;
      }
      if (!(e.ctrlKey || e.metaKey)) return;
      const k = e.key.toLowerCase();
      if (k === 'z' && !e.shiftKey) {
        e.preventDefault();
        undo();
      } else if ((k === 'z' && e.shiftKey) || k === 'y') {
        e.preventDefault();
        redo();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [undo, redo]);

  return { undo, redo, canUndo: undoStack.current.length > 0 || pending.current !== null, canRedo: redoStack.current.length > 0 };
}
