const cfg = host.config();
const base = String(cfg.base_url || "https://api.zoomeye.org").replace(/\/+$/, "");
const query = String(cfg.query || "").trim();
if (!cfg.api_key || !query) throw new Error("ZoomEye 需要 api_key 和 query");
const size = Math.min(1000, Math.max(1, Number(cfg.size) || 100));
const pages = Math.min(20, Math.max(1, Number(cfg.pages) || 1));
const assets = [];
function queryURL(path, pairs) {
  return base + path + "?" + pairs.map(([k,v]) => encodeURIComponent(k) + "=" + encodeURIComponent(String(v))).join("&");
}
function mapHost(x) {
  x = x || {};
  const ip = String(x.ip || x.ip_str || "").trim();
  const port = Number(x.port || 0);
  const domain = String(x.hostname || x.domain || x.site || "").replace(/^\*\./, "").trim();
  const service = x.service || {};
  const title = String(service.title || service.http && service.http.title || x.title || "");
  let url = String(x.url || "").trim();
  if (!url && (port === 80 || port === 443)) {
    const h = domain || ip;
    if (h) url = (port === 443 ? "https://" : "http://") + (h.includes(":") && !h.startsWith("[") ? "[" + h + "]" : h);
  }
  if (url) return {type:"service", url, ip, name:url, page_title:title};
  if (ip) return {type:"ip", ip, name:ip, open_ports:port > 0 ? [{port, service:String(service.name || service.product || "")}] : []};
  return domain ? {type:"subdomain", domain:domain.toLowerCase(), name:domain.toLowerCase()} : null;
}
for (let page = 1; page <= pages; page++) {
  const requestURL = queryURL("/api/v2/host/search", [["query", query], ["page", page], ["pagesize", size]]);
  const response = host.http({url:requestURL, method:"GET", headers:{"API-KEY":String(cfg.api_key)}, timeout_ms:30000});
  if (response.status < 200 || response.status >= 300) throw new Error("ZoomEye HTTP " + response.status);
  const data = JSON.parse(response.body);
  const rows = data.matches || data.data && (data.data.matches || data.data.list) || [];
  for (const row of rows) { const a = mapHost(row); if (a) assets.push(a); }
  host.log("ZoomEye page", page, "assets", assets.length);
  if (!rows || rows.length < size) break;
}
export function collect() { return assets; }
