"use client";

import * as React from "react";

import Link from "next/link";
import { usePathname } from "next/navigation";

import type { LucideIcon } from "lucide-react";
import { Layers } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Separator } from "@/components/ui/separator";
import { usePermissions } from "@/hooks/use-permissions";
import { useSpace } from "@/hooks/use-space";
import { spacesApi } from "@/lib/spaces-api";
import { cn } from "@/lib/utils";
import { NAV_PERM } from "@/navigation/sidebar/nav-permissions";
import { sidebarItems } from "@/navigation/sidebar/sidebar-items";

// 空间名缓存：功能栏在每次路由切换时都会重渲染，而空间名是低频变化的，
// 缓存住可以避免每点一次导航就多打一个请求。
const spaceNameCache = new Map<string, string>();

// 右侧功能区功能栏：把原先侧栏里的功能入口横向铺在内容区顶部，点一下切换页面。
// 权限过滤与侧栏同源（NAV_PERM），切换空间时由上层 layout 重新挂载，不留旧状态。
interface FlatNavItem {
  id: string;
  title: string;
  url: string;
  icon?: LucideIcon;
}

interface FlatNavGroup {
  id: number;
  label: string;
  items: FlatNavItem[];
}

function decode(path: string) {
  try {
    return decodeURIComponent(path);
  } catch {
    return path;
  }
}

export function FunctionBar() {
  const rawPath = usePathname();
  const path = decode(rawPath);
  const { ready, has } = usePermissions();
  const { t } = useTranslation();

  const groups = React.useMemo<FlatNavGroup[]>(() => {
    const title = (id: string, fallback: string) => t(`nav.${id}`, { defaultValue: fallback });
    return sidebarItems
      .filter((group) => group.id === 1)
      .map((g) => {
        const items: FlatNavItem[] = [];
        for (const it of g.items) {
          if (ready && NAV_PERM[it.id] && !has(NAV_PERM[it.id])) continue;
          if ("url" in it && it.url) {
            items.push({ id: it.id, title: title(it.id, it.title), url: it.url, icon: it.icon });
          }
          // 父项带子页时把子页也铺平，保证每个入口都能直接点开。
          const subs = "subItems" in it && it.subItems ? it.subItems : [];
          for (const sub of subs) {
            items.push({ id: sub.id, title: title(sub.id, sub.title), url: sub.url, icon: sub.icon ?? it.icon });
          }
        }
        return {
          id: g.id,
          label: g.label ? t(`navGroup.${g.id}`, { defaultValue: g.label }) : "",
          items,
        };
      })
      .filter((g) => g.items.length > 0);
  }, [ready, has, t]);

  // 高亮一个入口：先精确匹配，再退化为最长前缀匹配（避免 /system/intercept/approvals
  // 同时点亮 /system/intercept）。
  const activeUrl = React.useMemo(() => {
    const urls = groups.flatMap((g) => g.items.map((it) => it.url));
    const exact = urls.find((u) => u === path);
    if (exact) return exact;
    return (
      urls
        .filter((u) => path === u || path.startsWith(u.endsWith("/") ? u : `${u}/`))
        .sort((a, b) => b.length - a.length)[0] ?? ""
    );
  }, [groups, path]);

  // 当前空间名：进空间后功能栏只显示"空间管理"会让人不知道自己在哪里，
  // 这里直接显示空间名，点它仍然回空间列表（可切换）。
  const { spaceId } = useSpace();
  const [spaceName, setSpaceName] = React.useState<string>(() =>
    spaceId ? (spaceNameCache.get(spaceId) ?? "") : "",
  );
  React.useEffect(() => {
    if (!spaceId) {
      setSpaceName("");
      return;
    }
    const cached = spaceNameCache.get(spaceId);
    if (cached) {
      setSpaceName(cached);
      return;
    }
    let alive = true;
    void spacesApi
      .get(spaceId)
      .then((sp) => {
        const name = (sp?.name ?? "").trim();
        if (name) spaceNameCache.set(spaceId, name);
        if (alive) setSpaceName(name);
      })
      .catch(() => {
        // 拉不到就退回原样显示"空间管理"，不因为一个装饰性信息挡住导航可用性
        if (alive) setSpaceName("");
      });
    return () => {
      alive = false;
    };
  }, [spaceId]);

  const barRef = React.useRef<HTMLElement>(null);
  // 进页面或切换功能时把当前入口滚进可视区，窄屏也不会把高亮项藏在屏幕外。
  React.useEffect(() => {
    if (!activeUrl) return;
    const el = barRef.current?.querySelector<HTMLElement>('[data-active="true"]');
    el?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [activeUrl]);

  // 功能栏只属于「空间内的业务页」：仪表盘、对话、任务、发现、流量、资产、空间维度，
  // 以及空间工作台 /spaces/detail。左侧系统页（LLM/Agent/MCP/拦截规则…）是平台级配置，
  // 不按空间取数，所以整条不渲染；空间列表 /spaces 同理。
  const spaceUrls = React.useMemo(() => groups.flatMap((g) => g.items.map((it) => it.url)), [groups]);
  const inSpaceFunction = React.useMemo(() => {
    if (path === "/spaces/detail" || path.startsWith("/spaces/detail/")) return true;
    return spaceUrls.some((url) => path === url || path.startsWith(url.endsWith("/") ? url : `${url}/`));
  }, [path, spaceUrls]);
  if (!inSpaceFunction) return null;

  return (
    <nav
      ref={barRef}
      aria-label="功能区"
      className={cn(
        "no-scrollbar flex h-11 shrink-0 items-center gap-1 overflow-x-auto border-b bg-background/60 px-3 backdrop-blur-md md:px-4",
        "[html[data-navbar-style=sticky]_&]:sticky [html[data-navbar-style=sticky]_&]:top-12 [html[data-navbar-style=sticky]_&]:z-40",
      )}
    >
      {groups.map((group, gi) => (
        <React.Fragment key={group.id}>
          {gi > 0 && <Separator orientation="vertical" className="mx-1.5 data-[orientation=vertical]:h-4" />}
          {gi === 0 && (
            <>
              <Link
                href="/spaces"
                prefetch={false}
                data-active={path.startsWith("/spaces")}
                aria-current={path.startsWith("/spaces") ? "page" : undefined}
                className={cn(
                  "inline-flex shrink-0 items-center gap-1.5 rounded-md px-2.5 py-1.5 text-muted-foreground text-sm transition-colors hover:bg-accent hover:text-foreground",
                  path.startsWith("/spaces") && "bg-accent font-medium text-foreground shadow-xs ring-1 ring-border",
                )}
              >
                <Layers className="size-4 shrink-0" strokeWidth={1.8} />
                <span
                  className="max-w-32 truncate whitespace-nowrap"
                  title={
                    spaceName
                      ? `当前空间：${spaceName}（点击切换空间）`
                      : "空间管理（点击选择空间）"
                  }
                >
                  {spaceName || "空间管理"}
                </span>
                {spaceId ? (
                  <span className="font-mono text-[10px] text-muted-foreground/60">#{spaceId}</span>
                ) : null}
              </Link>
              <Separator orientation="vertical" className="mx-1.5 data-[orientation=vertical]:h-4" />
            </>
          )}
          <span className="mx-1 shrink-0 font-medium text-[11px] text-muted-foreground/70">{group.label}</span>
          {group.items.map((item) => {
            const Icon = item.icon;
            const active = item.url === activeUrl;
            return (
              <Link
                key={item.id}
                href={item.url}
                prefetch={false}
                data-active={active}
                aria-current={active ? "page" : undefined}
                className={cn(
                  "inline-flex shrink-0 items-center gap-1.5 rounded-md px-2.5 py-1.5 text-muted-foreground text-sm transition-colors hover:bg-accent hover:text-foreground",
                  active && "bg-accent font-medium text-foreground shadow-xs ring-1 ring-border",
                )}
              >
                {Icon && <Icon className="size-4 shrink-0" strokeWidth={1.8} />}
                <span className="whitespace-nowrap">{item.title}</span>
              </Link>
            );
          })}
        </React.Fragment>
      ))}
    </nav>
  );
}
