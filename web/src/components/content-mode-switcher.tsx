"use client";

import { useTranslation } from "react-i18next";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";

export type ContentMode = "guide" | "source";

export function ContentModeSwitcher({ mode, onChange }: { mode: ContentMode; onChange: (mode: ContentMode) => void }) {
  const { t } = useTranslation();
  return (
    <Tabs value={mode} onValueChange={(value) => onChange(value as ContentMode)}>
      <TabsList>
        <TabsTrigger value="guide">{t("contentGuide.guideTab")}</TabsTrigger>
        <TabsTrigger value="source">{t("contentGuide.sourceTab")}</TabsTrigger>
      </TabsList>
    </Tabs>
  );
}
