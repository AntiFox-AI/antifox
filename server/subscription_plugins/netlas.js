const cfg = host.config();
const base = String(cfg.base_url || "https://app.netlas.io").replace(/\/+$/, "");
const query = String(cfg.query || "").trim();
if (!cfg.api_key || !query) throw new Error("Netlas 需要 api_key 和 query");
const size = Math.min(1000, Math.max(1, Number(cfg.size) || 100));
const pages = Math.min(20, Math.max(1, Number(cfg.pages) || 1));
const apiPath = String(cfg.api_path || "/api/responses/");
const assets = [];
function queryURL(path, pairs) {
  return base + path + "?" + pairs.map(([k,v]) => encodeURIComponent(k) + "=" + encodeURIComponent(String(v))).join("&");
}
function mapResponse(x) {
  x = x || {};
  const data = x.data || x;
  const ip = String(data.ip || data.ip_str || "").trim();
  const port = Number(data.port || 0);
  const domain = String(data.host || data.domain || data.hostname || "").replace(/^\*\./, "").trim();
  const http = data.http || {};
  let url = String(data.url || "").trim();
  if (!url && (port === 80 || port === 443)) {
    const h = domain || ip;
    if (h) url = (port === 443 ? "https://" : "http://") + (h.includes(":") && !h.startsWith("[") ? "[" + h + "]" : h);
  }
  if (url) return {type:"service", url, ip, name:url, page_title:String(http.title || data.title || "")};
  if (ip) return {type:"ip", ip, name:ip, open_ports:port ? [{port, service:String(data.protocol || data.service || "")}] : []};
  return domain ? {type:"subdomain", domain:domain.toLowerCase(), name:domain.toLowerCase()} : null;
}
for (let page = 1; page <= pages; page++) {
  const requestURL = queryURL(apiPath, [["q", query], ["limit", size], ["start", (page - 1) * size]]);
  const response = host.http({url:requestURL, method:"GET", headers:{"X-API-Key":String(cfg.api_key)}, timeout_ms:30000});
  if (response.status < 200 || response.status >= 300) throw new Error("Netlas HTTP " + response.status);
  const data = JSON.parse(response.body);
  const rows = data.items || data.data && (data.data.items || data.data) || data.results || [];
  for (const row of rows) { const a = mapResponse(row); if (a) assets.push(a); }
  host.log("Netlas page", page, "assets", assets.length);
  if (!Array.isArray(rows) || rows.length < size) break;
}
export function collect() { return {assets}; }
