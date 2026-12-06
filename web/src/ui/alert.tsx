import { useEffect, useState, type ReactNode } from "react";
import { Alert } from "./icons";
import { Modal } from "./kit";

/**
 * 全局错误弹窗：表单在长页面底部提交时，顶部的 ErrBar 往往在屏幕外，
 * 用户只会觉得「点了没反应」。这里给出一条与页面滚动位置无关的提醒。
 *
 * 用法（任意位置，包括 async 回调）：showAlert("请先给你的 Agent 起一个名称")
 * 宿主 <AlertHost/> 在 App 根部挂一次即可。
 */
export type AlertItem = { title: string; text: string };

let current: AlertItem | null = null;
const listeners = new Set<(a: AlertItem | null) => void>();

function emit() {
  for (const l of listeners) l(current);
}

export function showAlert(text: string, title = "请先完成这一步"): void {
  current = { title, text };
  emit();
}

export function closeAlert(): void {
  current = null;
  emit();
}

export function AlertHost(): ReactNode {
  const [item, setItem] = useState<AlertItem | null>(current);

  useEffect(() => {
    listeners.add(setItem);
    return () => {
      listeners.delete(setItem);
    };
  }, []);

  if (!item) return null;
  return (
    <Modal
      title={item.title}
      onClose={closeAlert}
      width={440}
      footer={<button type="button" className="btn primary" autoFocus onClick={closeAlert}>知道了</button>}
    >
      <div className="alert-body">
        <span className="alert-ic"><Alert size={16} /></span>
        <span>{item.text}</span>
      </div>
    </Modal>
  );
}
