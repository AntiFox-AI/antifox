"use client";

import { useEffect, useState } from "react";

export const SPACE_KEY = "antifox_space_id";
export const SPACE_EVENT = "antifox:space-change";

// 空间选择存 sessionStorage 而不是 localStorage。
//
// 为什么：localStorage 是**同源所有标签页共享**的，配合下面监听的 `storage` 事件
// 会跨标签页广播——在标签页 B 切换空间，标签页 A 会立刻被同步成同一个空间。
// 结果是"复制标签页想并排看两个空间"永远做不到，两个页签像被绑在一起。
//
// sessionStorage 每个标签页独立：复制标签页时继承一次初值，之后各自变化，互不影响。
// 代价是关掉浏览器后不记得上次的空间（下次进来需重选）——这是换取多标签页并行
// 必须付的成本，且比"永远看不了两个空间"划算得多。
export function getSpaceId() {
  if (typeof window === "undefined") return "";
  try {
    const cur = sessionStorage.getItem(SPACE_KEY);
    if (cur !== null) return cur || "";
    // 兼容迁移：旧版本存在 localStorage 里，首次读取时带一份到本标签页
    // （只写入 sessionStorage，不删 localStorage，避免影响其他仍在跑的旧标签页）
    const legacy = localStorage.getItem(SPACE_KEY);
    if (legacy) {
      sessionStorage.setItem(SPACE_KEY, legacy);
      return legacy;
    }
  } catch {
    // Safari 隐私模式等场景 sessionStorage 可能抛错，降级为"无空间"
  }
  return "";
}

export function setSpaceId(spaceId: string) {
  if (typeof window === "undefined") return;
  try {
    if (spaceId) sessionStorage.setItem(SPACE_KEY, spaceId);
    else sessionStorage.removeItem(SPACE_KEY);
  } catch {
    // 存储不可用时不阻断切换（本次会话内仍可通过 URL ?space= 指定）
  }
  // 只做**本标签页内**的组件同步，不跨标签页
  window.dispatchEvent(new CustomEvent(SPACE_EVENT, { detail: { spaceId } }));
}

export function useSpace() {
  const [spaceId, update] = useState("");
  useEffect(() => {
    const sync = () => update(getSpaceId());
    sync();
    window.addEventListener(SPACE_EVENT, sync);
    // 刻意不监听 "storage"：那是跨标签页广播，正是"两个标签页无法独立选空间"的根源。
    return () => {
      window.removeEventListener(SPACE_EVENT, sync);
    };
  }, []);
  return { spaceId, setSpaceId };
}