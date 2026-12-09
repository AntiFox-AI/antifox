"use client";

import * as React from "react";

import { AlertTriangleIcon, Loader2Icon, RefreshCwIcon } from "lucide-react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog } from "@/components/ui/dialog";
import { DialogPanel } from "@/components/ui/dialog-panel";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { getSpaceId } from "@/hooks/use-space";
import {
  type AssetExclusion,
  type AssetExclusionKind,
  assetDomainRemovalApi,
  type DomainRemovalIPPolicy,
  type DomainRemovalPreview,
  type DomainRemovalRequest,
  type DomainRemovalSource,
  isExpiredDomainRemovalPreview,
  splitDomainList,
} from "@/lib/asset-domain-removal-api";

interface RemovalDialogProps {
  spaceId: string;
  source: DomainRemovalSource;
  selectedDomains: string[];
  dsl: string;
  filteredCount: number;
  canFilter: boolean;
  onClose: () => void;
  onRemoved: () => void;
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

const countTypes = ["root_domain", "subdomain", "service", "endpoint", "ip"] as const;

export function AssetDomainRemovalDialog({
  spaceId,
  source: initialSource,
  selectedDomains,
  dsl,
  filteredCount,
  canFilter,
  onClose,
  onRemoved,
}: RemovalDialogProps) {
  const { t } = useTranslation();
  const [source, setSource] = React.useState(initialSource);
  const [text, setText] = React.useState("");
  const [ipPolicy, setIPPolicy] = React.useState<DomainRemovalIPPolicy>("remove");
  const [excludeFuture, setExcludeFuture] = React.useState(true);
  const [reason, setReason] = React.useState("");
  const [preview, setPreview] = React.useState<DomainRemovalPreview | null>(null);
  const [previewRequest, setPreviewRequest] = React.useState<DomainRemovalRequest | null>(null);
  const [confirmation, setConfirmation] = React.useState("");
  const [busy, setBusy] = React.useState<"preview" | "remove" | null>(null);
  const [error, setError] = React.useState("");
  const pending = React.useRef(false);
  const controller = React.useRef<AbortController | null>(null);
  const id = React.useId();

  React.useEffect(() => () => controller.current?.abort(), []);

  const invalidate = () => {
    setPreview(null);
    setPreviewRequest(null);
    setConfirmation("");
    setError("");
  };
  const changeSource = (value: string) => {
    invalidate();
    setSource(value as DomainRemovalSource);
  };
  const inputDomains = splitDomainList(text);
  const hasDomains = source === "selected" ? selectedDomains.length > 0 : inputDomains.length > 0;
  const canPreview = spaceId !== "" && (source === "filtered" ? canFilter && filteredCount > 0 : hasDomains);
  // A root name for a single-root operation; a fixed phrase for batch operations.
  const confirmationText = preview?.root_count === 1 && preview.domains[0] ? preview.domains[0] : "REMOVE";

  async function loadPreview() {
    if (pending.current || !canPreview) return;
    pending.current = true;
    setBusy("preview");
    invalidate();
    controller.current?.abort();
    const abort = new AbortController();
    controller.current = abort;
    const request: DomainRemovalRequest = {
      domains: source === "selected" ? selectedDomains : source === "filtered" ? [] : inputDomains,
      mode: source === "keep" ? "keep" : source === "filtered" ? "filtered" : "remove",
      ...(source === "filtered" ? { dsl } : {}),
      ip_policy: ipPolicy,
      exclude_future: excludeFuture,
      reason: reason.trim(),
    };
    try {
      const result = await assetDomainRemovalApi.preview(spaceId, request, abort.signal);
      if (abort.signal.aborted || getSpaceId() !== spaceId) return;
      setPreview(result);
      setPreviewRequest(request);
    } catch (e) {
      if (!abort.signal.aborted) setError(message(e));
    } finally {
      pending.current = false;
      if (!abort.signal.aborted) setBusy(null);
    }
  }

  async function remove() {
    if (pending.current || !preview?.preview_token || !previewRequest || confirmation !== confirmationText) return;
    pending.current = true;
    setBusy("remove");
    setError("");
    controller.current?.abort();
    const abort = new AbortController();
    controller.current = abort;
    try {
      const result = await assetDomainRemovalApi.remove(
        spaceId,
        {
          ...previewRequest,
          preview_token: preview.preview_token,
        },
        abort.signal,
      );
      if (abort.signal.aborted || getSpaceId() !== spaceId) return;
      toast.success(t("assets.domainRemoval.removed", { count: result.total, roots: result.root_count }));
      onRemoved();
      onClose();
    } catch (e) {
      if (abort.signal.aborted) return;
      if (isExpiredDomainRemovalPreview(e)) {
        invalidate();
        setError(t("assets.domainRemoval.expired"));
      } else {
        setError(message(e));
      }
    } finally {
      pending.current = false;
      if (!abort.signal.aborted) setBusy(null);
    }
  }

  const noEffect =
    preview !== null &&
    preview.total === 0 &&
    preview.exclusions_added === 0 &&
    preview.ip_exclusions_added === 0 &&
    preview.ip_updated_count === 0;

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !pending.current) onClose();
      }}
    >
      <DialogPanel
        title={t("assets.domainRemoval.title")}
        description={t("assets.domainRemoval.description")}
        width="sm:max-w-3xl"
        showClose={!busy}
        footer={
          <>
            <span className="mr-auto text-xs text-muted-foreground">{t("assets.domainRemoval.spaceOnly")}</span>
            <Button variant="outline" disabled={!!busy} onClick={onClose}>
              {t("assets.domainRemoval.cancel")}
            </Button>
            {preview ? (
              <>
                <Button variant="outline" disabled={!!busy} onClick={invalidate}>
                  {t("assets.domainRemoval.edit")}
                </Button>
                <Button
                  variant="destructive"
                  disabled={!!busy || noEffect || confirmation !== confirmationText}
                  onClick={() => void remove()}
                >
                  {busy === "remove" && <Loader2Icon className="size-4 animate-spin" />}
                  {t(busy === "remove" ? "assets.domainRemoval.removing" : "assets.domainRemoval.confirm")}
                </Button>
              </>
            ) : (
              <Button disabled={!!busy || !canPreview} onClick={() => void loadPreview()}>
                {busy === "preview" && <Loader2Icon className="size-4 animate-spin" />}
                {t(busy === "preview" ? "assets.domainRemoval.previewing" : "assets.domainRemoval.preview")}
              </Button>
            )}
          </>
        }
      >
        <div className="space-y-5">
          {error && (
            <p
              role="alert"
              className="rounded-md border border-destructive/30 bg-destructive/5 p-3 text-sm text-destructive"
            >
              {error}
            </p>
          )}
          {!preview ? (
            <fieldset disabled={!!busy} className="space-y-4 disabled:opacity-70">
              <div className="space-y-2">
                <Label htmlFor={`${id}-source`}>{t("assets.domainRemoval.source")}</Label>
                <Select value={source} onValueChange={changeSource}>
                  <SelectTrigger id={`${id}-source`} className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="selected" disabled={selectedDomains.length === 0}>
                      {t("assets.domainRemoval.selected", { count: selectedDomains.length })}
                    </SelectItem>
                    <SelectItem value="paste">{t("assets.domainRemoval.paste")}</SelectItem>
                    <SelectItem value="filtered" disabled={!canFilter}>
                      {t("assets.domainRemoval.filtered")}
                    </SelectItem>
                    <SelectItem value="keep">{t("assets.domainRemoval.keep")}</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              {source === "selected" ? (
                <div className="max-h-36 overflow-auto rounded-md border bg-muted/30 p-3 font-mono text-xs break-all">
                  {selectedDomains
                    .join("\n")
                    .split("\n")
                    .map((domain) => (
                      <div key={domain}>{domain}</div>
                    ))}
                </div>
              ) : source === "filtered" ? (
                <div className="rounded-md border bg-muted/30 p-3 text-sm">
                  <p>{t("assets.domainRemoval.filteredHint", { count: filteredCount })}</p>
                  <p className="mt-2 break-all font-mono text-xs text-muted-foreground">
                    {dsl || t("assets.domainRemoval.noFilter")}
                  </p>
                </div>
              ) : (
                <div className="space-y-2">
                  <Label htmlFor={`${id}-domains`}>
                    {t(source === "keep" ? "assets.domainRemoval.keepList" : "assets.domainRemoval.domainList")}
                  </Label>
                  <Textarea
                    id={`${id}-domains`}
                    rows={6}
                    value={text}
                    className="font-mono text-xs"
                    placeholder={"sixjoy.com\nexample.com"}
                    onChange={(e) => {
                      invalidate();
                      setText(e.target.value);
                    }}
                  />
                  <p className="text-xs text-muted-foreground">
                    {t("assets.domainRemoval.listHint", { count: inputDomains.length })}
                  </p>
                  {source === "keep" && (
                    <p className="text-sm text-amber-700 dark:text-amber-400">{t("assets.domainRemoval.keepHint")}</p>
                  )}
                </div>
              )}
              <div className="space-y-2">
                <Label htmlFor={`${id}-ip`}>{t("assets.domainRemoval.ipPolicy")}</Label>
                <Select
                  value={ipPolicy}
                  onValueChange={(value) => {
                    invalidate();
                    setIPPolicy(value as DomainRemovalIPPolicy);
                  }}
                >
                  <SelectTrigger id={`${id}-ip`} className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="remove">{t("assets.domainRemoval.ipRemove")}</SelectItem>
                    <SelectItem value="exclude">{t("assets.domainRemoval.ipExclude")}</SelectItem>
                    <SelectItem value="keep">{t("assets.domainRemoval.ipKeep")}</SelectItem>
                  </SelectContent>
                </Select>
                <p className="text-xs text-muted-foreground">{t(`assets.domainRemoval.ipHint_${ipPolicy}`)}</p>
              </div>
              <label htmlFor={`${id}-exclude`} className="flex items-start gap-2 text-sm">
                <Checkbox
                  id={`${id}-exclude`}
                  checked={excludeFuture}
                  onCheckedChange={(value) => {
                    invalidate();
                    setExcludeFuture(value === true);
                  }}
                />
                <span>
                  {t("assets.domainRemoval.excludeFuture")}
                  <span className="mt-1 block text-xs text-muted-foreground">
                    {t("assets.domainRemoval.excludeHint")}
                  </span>
                </span>
              </label>
              <div className="space-y-2">
                <Label htmlFor={`${id}-reason`}>{t("assets.domainRemoval.reason")}</Label>
                <Input
                  id={`${id}-reason`}
                  value={reason}
                  maxLength={500}
                  placeholder={t("assets.domainRemoval.reasonPlaceholder")}
                  onChange={(e) => {
                    invalidate();
                    setReason(e.target.value);
                  }}
                />
              </div>
            </fieldset>
          ) : (
            <div className="space-y-4">
              <div className="rounded-lg border p-4">
                <p className="font-medium">
                  {t("assets.domainRemoval.impact", { count: preview.total, roots: preview.root_count })}
                </p>
                <dl className="mt-3 grid grid-cols-2 gap-3 sm:grid-cols-5">
                  {countTypes.map((type) => (
                    <div key={type}>
                      <dt className="text-xs text-muted-foreground">{t(`assets.domainRemoval.count_${type}`)}</dt>
                      <dd className="mt-1 text-lg font-semibold tabular-nums">{preview.counts[type] ?? 0}</dd>
                    </div>
                  ))}
                </dl>
                <div className="mt-3 max-h-32 overflow-auto border-t pt-3 font-mono text-xs break-all">
                  {preview.domains.map((domain) => (
                    <div key={domain}>{domain}</div>
                  ))}
                </div>
              </div>
              {preview.shared_ip_count > 0 && (
                <div className="flex gap-2 rounded-md border border-amber-500/40 bg-amber-500/5 p-3 text-sm text-amber-800 dark:text-amber-300">
                  <AlertTriangleIcon className="mt-0.5 size-4 shrink-0" />
                  <p>
                    {t(
                      preview.ip_policy === "keep"
                        ? "assets.domainRemoval.sharedKept"
                        : "assets.domainRemoval.sharedRemoved",
                      { count: preview.shared_ip_count },
                    )}
                  </p>
                </div>
              )}
              <p className="text-sm text-muted-foreground">
                {t("assets.domainRemoval.ipSummary", {
                  related: preview.related_ip_count,
                  updated: preview.ip_updated_count,
                })}
              </p>
              <p className="text-sm text-muted-foreground">
                {t("assets.domainRemoval.ruleSummary", {
                  domains: preview.exclusions_added,
                  ips: preview.ip_exclusions_added,
                })}
              </p>
              {!preview.exclude_future && (
                <p className="text-sm text-amber-700 dark:text-amber-400">{t("assets.domainRemoval.canReappear")}</p>
              )}
              <div
                role="note"
                className="space-y-2 rounded-md border border-destructive/30 bg-destructive/5 p-3 text-sm"
              >
                <p className="font-medium text-destructive">{t("assets.domainRemoval.permanent")}</p>
                <p>{t("assets.domainRemoval.historyKept")}</p>
              </div>
              {noEffect ? (
                <p className="text-sm text-muted-foreground">{t("assets.domainRemoval.noEffect")}</p>
              ) : (
                <div className="space-y-2">
                  <Label htmlFor={`${id}-confirmation`}>
                    {t("assets.domainRemoval.confirmLabel", { value: confirmationText })}
                  </Label>
                  <Input
                    id={`${id}-confirmation`}
                    value={confirmation}
                    autoComplete="off"
                    spellCheck={false}
                    disabled={!!busy}
                    placeholder={confirmationText}
                    onChange={(e) => setConfirmation(e.target.value)}
                  />
                </div>
              )}
            </div>
          )}
        </div>
      </DialogPanel>
    </Dialog>
  );
}

interface ExclusionsDialogProps {
  spaceId: string;
  onClose: () => void;
  onChanged: () => void;
}

export function AssetRootExclusionsDialog({ spaceId, onClose, onChanged }: ExclusionsDialogProps) {
  const { t } = useTranslation();
  const [items, setItems] = React.useState<AssetExclusion[]>([]);
  const [selected, setSelected] = React.useState<Set<string>>(new Set());
  const [filter, setFilter] = React.useState("");
  const [loading, setLoading] = React.useState(true);
  const [reloadKey, setReloadKey] = React.useState(0);
  const [releasing, setReleasing] = React.useState(false);
  const [confirming, setConfirming] = React.useState(false);
  const [error, setError] = React.useState("");
  const controller = React.useRef<AbortController | null>(null);
  const pending = React.useRef(false);
  const id = React.useId();

  // Each fetch owns its controller: Strict Mode's first cleanup aborts the first
  // request, and the second setup must be able to start a fresh one (a shared
  // "pending" flag would leave the table loading forever).
  const load = React.useCallback(() => setReloadKey((key) => key + 1), []);

  // biome-ignore lint/correctness/useExhaustiveDependencies: reloadKey is the explicit refetch trigger; it is read only as a dependency.
  React.useEffect(() => {
    const abort = new AbortController();
    controller.current = abort;
    setLoading(true);
    setError("");
    assetDomainRemovalApi
      .exclusions(spaceId, abort.signal)
      .then((result) => {
        if (abort.signal.aborted || getSpaceId() !== spaceId) return;
        setItems(result.items ?? []);
        setSelected(new Set());
        setConfirming(false);
      })
      .catch((e) => {
        if (!abort.signal.aborted) setError(message(e));
      })
      .finally(() => {
        if (!abort.signal.aborted) setLoading(false);
      });
    return () => abort.abort();
  }, [spaceId, reloadKey]);

  const key = (item: AssetExclusion) => `${item.kind}:${item.value}`;
  const visible = items.filter((item) =>
    `${item.value} ${item.reason}`.toLowerCase().includes(filter.trim().toLowerCase()),
  );
  const selectedItems = items.filter((item) => selected.has(key(item)));
  const allVisibleSelected = visible.length > 0 && visible.every((item) => selected.has(key(item)));
  const selectVisible = () => {
    setConfirming(false);
    setSelected((old) => {
      const next = new Set(old);
      for (const item of visible) {
        if (allVisibleSelected) next.delete(key(item));
        else next.add(key(item));
      }
      return next;
    });
  };

  async function release() {
    if (pending.current || selectedItems.length === 0 || !confirming) return;
    pending.current = true;
    setReleasing(true);
    setError("");
    controller.current?.abort();
    const abort = new AbortController();
    controller.current = abort;
    let deleted = 0;
    try {
      for (const kind of ["domain", "ip"] as AssetExclusionKind[]) {
        const values = selectedItems.filter((item) => item.kind === kind).map((item) => item.value);
        if (values.length === 0) continue;
        const result = await assetDomainRemovalApi.release(spaceId, kind, values, abort.signal);
        deleted += result.deleted;
        if (abort.signal.aborted || getSpaceId() !== spaceId) return;
      }
      toast.success(t("assets.domainRemoval.rulesReleased", { count: deleted }));
      onChanged();
      pending.current = false;
      load();
    } catch (e) {
      if (!abort.signal.aborted) setError(message(e));
      if (deleted > 0) {
        // A domain and IP release use separate API requests. Keep the successful
        // portion accurate if the second request fails, rather than retry it.
        setItems((old) => old.filter((item) => !(item.kind === "domain" && selected.has(key(item)))));
        setSelected(new Set(selectedItems.filter((item) => item.kind === "ip").map(key)));
        onChanged();
      }
    } finally {
      pending.current = false;
      if (!abort.signal.aborted) setReleasing(false);
    }
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !releasing) onClose();
      }}
    >
      <DialogPanel
        title={t("assets.domainRemoval.rulesTitle")}
        description={t("assets.domainRemoval.rulesHint")}
        width="sm:max-w-3xl"
        showClose={!releasing}
        footer={
          <>
            <span className="mr-auto text-xs text-muted-foreground">
              {t("assets.domainRemoval.rulesSelected", { count: selectedItems.length })}
            </span>
            <Button variant="outline" disabled={releasing} onClick={onClose}>
              {t("assets.domainRemoval.close")}
            </Button>
            <Button
              disabled={loading || releasing || selectedItems.length === 0 || !confirming}
              onClick={() => void release()}
            >
              {releasing && <Loader2Icon className="size-4 animate-spin" />}
              {t(releasing ? "assets.domainRemoval.releasing" : "assets.domainRemoval.release")}
            </Button>
          </>
        }
      >
        <div className="space-y-4">
          {error && (
            <p role="alert" className="rounded-md border border-destructive/30 p-3 text-sm text-destructive">
              {error}
            </p>
          )}
          <div className="flex gap-2">
            <Input
              aria-label={t("assets.domainRemoval.rulesSearch")}
              placeholder={t("assets.domainRemoval.rulesSearch")}
              value={filter}
              disabled={releasing}
              onChange={(e) => {
                setFilter(e.target.value);
                setConfirming(false);
              }}
            />
            <Button
              variant="outline"
              disabled={loading || releasing}
              onClick={() => void load()}
              aria-label={t("assets.refresh")}
            >
              <RefreshCwIcon className={loading ? "size-4 animate-spin" : "size-4"} />
            </Button>
          </div>
          <div className="overflow-x-auto rounded-md border">
            <table className="w-full text-left text-xs">
              <thead className="bg-muted/40">
                <tr>
                  <th className="w-10 p-3">
                    <Checkbox
                      disabled={loading || releasing || visible.length === 0}
                      checked={allVisibleSelected}
                      aria-label={t("assets.domainRemoval.selectVisible")}
                      onCheckedChange={selectVisible}
                    />
                  </th>
                  <th className="p-3 font-medium">{t("assets.domainRemoval.ruleValue")}</th>
                  <th className="p-3 font-medium">{t("assets.domainRemoval.ruleReason")}</th>
                  <th className="p-3 font-medium">{t("assets.domainRemoval.ruleCreated")}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((item) => (
                  <tr key={key(item)} className="border-t">
                    <td className="p-3">
                      <Checkbox
                        checked={selected.has(key(item))}
                        disabled={loading || releasing}
                        aria-label={item.value}
                        onCheckedChange={(value) => {
                          setConfirming(false);
                          setSelected((old) => {
                            const next = new Set(old);
                            if (value === true) next.add(key(item));
                            else next.delete(key(item));
                            return next;
                          });
                        }}
                      />
                    </td>
                    <td className="p-3">
                      <span className="mr-2 text-muted-foreground">
                        {t(
                          item.kind === "ip"
                            ? "assets.domainRemoval.count_ip"
                            : "assets.domainRemoval.count_root_domain",
                        )}
                      </span>
                      <span className="break-all font-mono">{item.value}</span>
                    </td>
                    <td className="max-w-56 break-words p-3">{item.reason || "—"}</td>
                    <td className="whitespace-nowrap p-3 text-muted-foreground">
                      {item.created_by || "—"}
                      <br />
                      {new Date(item.created_at).toLocaleString()}
                    </td>
                  </tr>
                ))}
                {visible.length === 0 && (
                  <tr>
                    <td colSpan={4} className="p-8 text-center text-muted-foreground">
                      {t(loading ? "assets.domainRemoval.loadingRules" : "assets.domainRemoval.noRules")}
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
          <p className="text-sm text-muted-foreground">{t("assets.domainRemoval.releaseHint")}</p>
          {selectedItems.length > 0 && (
            <label htmlFor={`${id}-release`} className="flex items-start gap-2 text-sm">
              <Checkbox
                id={`${id}-release`}
                disabled={releasing}
                checked={confirming}
                onCheckedChange={(value) => setConfirming(value === true)}
              />
              <span>{t("assets.domainRemoval.releaseConfirm")}</span>
            </label>
          )}
        </div>
      </DialogPanel>
    </Dialog>
  );
}
