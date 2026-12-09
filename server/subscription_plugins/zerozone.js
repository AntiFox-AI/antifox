const cfg = host.config();
const base = String(cfg.base_url || "https://0.zone").replace(/\/+$/, "");
const query = String(cfg.query || "").trim();
if (!cfg.zone_key_id || !query) throw new Error("0.zone 需要 zone_key_id 和 query");
const path = String(cfg.api_path || "/api/v1/asset/search");
const size = Math.min(1000, Math.max(1, Number(cfg.size) || 100));
const pages = Math.min(20, Math.max(1, Number(cfg.pages) || 1));
const assets = [];
function mapAsset(x) {
  x = x || {};
  const ip = String(x.ip || x.ip_address || "").trim();
  const domain = String(x.domain || x.host || x.hostname || "").replace(/^\*\./, "").trim();
  const port = Number(x.port || 0);
  let url = String(x.url || "").trim();
  if (!url && (port === 80 || port === 443)) {
    const h = domain || ip;
    if (h) url = (port === 443 ? "https://" : "http://") + (h.includes(":") && !h.startsWith("[") ? "[" + h + "]" : h);
  }
  if (url) return {type:"service", url, ip, name:url, page_title:String(x.title || "")};
  if (ip) return {type:"ip", ip, name:ip, open_ports:port ? [{port, service:String(x.service || "")}] : []};
  return domain ? {type:"subdomain", domain:domain.toLowerCase(), name:domain.toLowerCase()} : null;
}
for (let page = 1; page <= pages; page++) {
  const response = host.http({url:base + path, method:"POST", headers:{"Content-Type":"application/json", "X-Zone-Key-Id":String(cfg.zone_key_id)}, body:{query, page, size}, timeout_ms:30000});
  if (response.status < 200 || response.status >= 300) throw new Error("0.zone HTTP " + response.status);
  const data = JSON.parse(response.body);
  const rows = data.data && (data.data.items || data.data.list || data.data) || data.items || data.results || [];
  if (!Array.isArray(rows)) throw new Error("0.zone 返回格式无法识别，请核对 API 账户文档");
  for (const row of rows) { const a = mapAsset(row); if (a) assets.push(a); }
  host.log("0.zone page", page, "assets", assets.length);
  if (rows.length < size) break;
}
export function collect() { return assets; }
