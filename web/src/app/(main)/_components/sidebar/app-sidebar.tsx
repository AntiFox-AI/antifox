"use client";

import { useMemo } from "react";

import Link from "next/link";

import { useTranslation } from "react-i18next";
import { useShallow } from "zustand/react/shallow";

import { AntifoxLogo } from "@/components/antifox-logo";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar";
import { APP_CONFIG } from "@/config/app-config";
import { useCurrentUser } from "@/hooks/use-current-user";
import { usePermissions } from "@/hooks/use-permissions";
import { NAV_PERM } from "@/navigation/sidebar/nav-permissions";
import { sidebarItems } from "@/navigation/sidebar/sidebar-items";
import { usePreferencesStore } from "@/stores/preferences/preferences-provider";

import { NavMain } from "./nav-main";
import { NavUser } from "./nav-user";

export function AppSidebar({ ...props }: React.ComponentProps<typeof Sidebar>) {
  const currentUser = useCurrentUser();
  const { sidebarVariant, sidebarCollapsible, isSynced } = usePreferencesStore(
    useShallow((s) => ({
      sidebarVariant: s.sidebarVariant,
      sidebarCollapsible: s.sidebarCollapsible,
      isSynced: s.isSynced,
    })),
  );

  const variant = isSynced ? sidebarVariant : props.variant;
  const collapsible = isSynced ? sidebarCollapsible : props.collapsible;
  const { ready, has } = usePermissions();
  const { t } = useTranslation();
  const systemItems = useMemo(() => {
    const tr = <T extends { id: string; title: string }>(item: T): T => ({
      ...item,
      title: t(`nav.${item.id}`, { defaultValue: item.title }),
    });
    return sidebarItems
      .filter((group) => group.id === 2)
      .map((group) => ({
        ...group,
        label: group.label ? t(`navGroup.${group.id}`, { defaultValue: group.label }) : group.label,
        items: group.items
          .filter((item) => !ready || !NAV_PERM[item.id] || has(NAV_PERM[item.id]))
          .map((item) =>
            "subItems" in item && item.subItems ? { ...tr(item), subItems: item.subItems.map(tr) } : tr(item),
          ),
      }))
      .filter((group) => group.items.length > 0);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ready, has, t]);

  return (
    <Sidebar {...props} variant={variant} collapsible={collapsible}>
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton asChild>
              <Link prefetch={false} href="/function/tasks">
                <AntifoxLogo className="size-8 shrink-0" />
                <span className="font-semibold text-base">{APP_CONFIG.name}</span>
                <span className="rounded-full border border-primary/20 bg-primary/10 px-1.5 py-0.5 font-medium text-[10px] text-primary leading-none">
                  {APP_CONFIG.version}
                </span>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
        <SidebarMenu>
          {/* 总览（数据看板）放在研究空间之上：它是跨空间的全局视角，
              先进总览看整体进度，再下钻到具体空间。 */}
          <SidebarMenuItem>
            <SidebarMenuButton asChild>
              <Link href="/overview">
                <span>◉</span>
                <span>总览</span>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
          <SidebarMenuItem>
            <SidebarMenuButton asChild>
              <Link href="/spaces">
                <span>◈</span>
                <span>研究空间</span>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
          {/* 专项测试：按单个漏洞（POC）批量复测资产的任务空间，与研究空间平级。 */}
          <SidebarMenuItem>
            <SidebarMenuButton asChild>
              <Link href="/special-tests">
                <span>◐</span>
                <span>专项测试</span>
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        <NavMain items={systemItems} />
      </SidebarContent>
      <SidebarFooter>
        <NavUser user={currentUser} />
      </SidebarFooter>
    </Sidebar>
  );
}
