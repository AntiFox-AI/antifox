"use client";

import { Suspense, useEffect } from "react";

import { useRouter, useSearchParams } from "next/navigation";

import { useSpace } from "@/hooks/use-space";

// 「空间总览」已合并进「空间维度」：总览、线索、半条链、发现、资产接口参数与关系
// 现在同属一个空间页面（/function/research）。这里只做兼容跳转，保留旧链接可用。
export default function Page() {
  return (
    <Suspense fallback={null}>
      <Redirect />
    </Suspense>
  );
}

function Redirect() {
  const router = useRouter();
  const params = useSearchParams();
  const { spaceId } = useSpace();
  const id = params.get("space") || spaceId;

  useEffect(() => {
    router.replace(id ? `/function/research?space=${encodeURIComponent(id)}` : "/spaces");
  }, [router, id]);

  return <p className="p-6 text-muted-foreground text-sm">空间总览已合并进「空间维度」，正在跳转…</p>;
}
