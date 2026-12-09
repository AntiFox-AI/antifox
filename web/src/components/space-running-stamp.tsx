"use client";

// 空间「进行中」盖章：AI 测试与 XSS 扫描是**两个独立状态**，各自一枚。
//
// 为什么必须分开：两者的驱动方式完全不同——AI 测试在烧 token、跑智能体；
// XSS 扫描是纯工具发包、不经过模型。合并成一个"进行中"会让用户误判
// "这个空间在花钱"，或者反过来以为"没在花钱所以没在扫"。
//
// 视觉：圆形双环盖章（同一套语言，靠颜色+文字区分），两种同时进行时并排显示。
// 之所以用盖章而不是铺满卡片的水印：水印会压住正文，印章只占右上角。

import { cn } from "@/lib/utils";

type Kind = "ai" | "xss";

const STYLE: Record<Kind, { ring: string; text: string; label: string; sub: string }> = {
  ai: {
    ring: "border-violet-600/70 text-violet-700 dark:border-violet-400/70 dark:text-violet-300",
    text: "ring-violet-600/30 dark:ring-violet-400/30",
    label: "进行中",
    sub: "AI 测试",
  },
  xss: {
    ring: "border-emerald-600/70 text-emerald-700 dark:border-emerald-400/70 dark:text-emerald-300",
    text: "ring-emerald-600/30 dark:ring-emerald-400/30",
    label: "进行中",
    sub: "XSS 扫描",
  },
};

function Stamp({ kind }: { kind: Kind }) {
  const s = STYLE[kind];
  return (
    <div
      className={cn(
        "flex size-[68px] -rotate-12 flex-col items-center justify-center rounded-full border-[3px]",
        s.ring,
      )}
    >
      <div className={cn("flex size-full flex-col items-center justify-center rounded-full ring-1 ring-inset", s.text)}>
        <span className="font-bold text-[11px] leading-none tracking-widest">{s.label}</span>
        <span className="mt-1 font-medium text-[8px] leading-none opacity-80">{s.sub}</span>
      </div>
    </div>
  );
}

export function SpaceRunningStamps({
  xssRunning,
  aiRunning,
  className,
}: {
  xssRunning: boolean;
  aiRunning: boolean;
  className?: string;
}) {
  if (!xssRunning && !aiRunning) return null;
  return (
    <div
      aria-hidden
      className={cn("pointer-events-none absolute top-2 right-2 z-20 flex select-none gap-1.5", className)}
    >
      {aiRunning ? <Stamp kind="ai" /> : null}
      {xssRunning ? <Stamp kind="xss" /> : null}
    </div>
  );
}

// 兼容旧调用名（研究空间页曾用单数形式）。
export const SpaceRunningStamp = SpaceRunningStamps;
