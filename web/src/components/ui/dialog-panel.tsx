"use client";

// 二级弹窗外壳：固定头 / 滚动体 / 固定脚。
//
// 为什么不能直接用 DialogContent 的默认样式：它把 `overflow-y-auto` 和 `rounded-xl`
// 放在同一个元素上，滚动条会压在圆角里，视觉上像"内容被切掉一块"；
// 而且右上角关闭按钮是 absolute 定位，标题长了会被它遮住。
//
// 这里把职责拆开：
//   · 外壳：负责圆角、边框、最大高度，`overflow-hidden` 保证圆角干净；
//   · 头部/底部：`shrink-0`，始终可见；
//   · 中间：唯一可滚动区域，`min-h-0 flex-1` 才能正确收缩（flex 子项默认 min-height:auto 不会缩）。
// 结果是滚动条出现在中间区域的内边距里，四角圆整，标题也不会被关闭按钮压住。

import type { ReactNode } from "react";

import { XIcon } from "lucide-react";

import { DialogClose, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

export function DialogPanel({
  title,
  badge,
  description,
  footer,
  children,
  width = "sm:max-w-2xl",
  bodyClassName,
  showClose = true,
}: {
  title: ReactNode;
  badge?: ReactNode;
  description?: ReactNode;
  footer?: ReactNode;
  children: ReactNode;
  /** 覆盖宽度（默认 2xl）。宽度必须带 sm: 前缀，否则会被 DialogContent 的 sm:max-w-sm 压回 384px。 */
  width?: string;
  bodyClassName?: string;
  /** 是否显示右上角关闭按钮（默认显示）。 */
  showClose?: boolean;
}) {
  return (
    <DialogContent
      showCloseButton={false}
      className={cn(
        // 不写 gap：默认 gap-4 会在头/体/脚之间再塞 4 个间距，和 border 叠起来很难看
        "flex max-h-[85dvh] w-full max-w-[calc(100%-2rem)] flex-col gap-0 overflow-hidden p-0",
        width,
      )}
    >
      {showClose ? <PanelClose /> : null}
      <DialogHeader className="shrink-0 gap-1 border-b px-5 py-3.5 pr-12">
        <DialogTitle className="flex flex-wrap items-center gap-2 text-sm">{title}</DialogTitle>
        {description ? (
          <DialogDescription className="break-all text-xs leading-relaxed">{description}</DialogDescription>
        ) : null}
        {badge ? <div className="pt-1">{badge}</div> : null}
      </DialogHeader>

      <div className={cn("min-h-0 flex-1 overflow-y-auto px-5 py-4", bodyClassName)}>{children}</div>

      {footer ? (
        <div className="flex shrink-0 flex-wrap items-center gap-2 border-t bg-muted/30 px-5 py-3">
          {footer}
        </div>
      ) : null}
    </DialogContent>
  );
}

// PanelClose 用 Dialog 自带的 Close：Esc、遮罩点击、焦点回收都由 Radix 统一管理，
// 自己写 onClick 会绕开这些行为（比如关闭后焦点回不到触发按钮）。
// 头部留了 pr-12 给它，所以标题再长也不会被压住。
export function PanelClose() {
  return (
    <DialogClose asChild>
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label="关闭"
        className="absolute top-2.5 right-2.5 z-10 text-muted-foreground hover:text-foreground"
      >
        <XIcon className="size-4" />
      </Button>
    </DialogClose>
  );
}
