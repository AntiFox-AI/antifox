const cfg = host.config();
const base = String(cfg.base_url || "https://quake.360.net").replace(/\/+$/, "");
const query = String(cfg.query || "").trim();
if (!cfg.api_key || !query) throw new Error("Quake 需要 api_key 和 query");
const size = Math.min(500, Math.max(1, Number(cfg.size) || 100));
const pages = Math.min(20, Math.max(1, Number(cfg.pages) || 1));
const assets = [];
function makeAsset(x) {
  x = x || {};
  const ip = String(x.ip || x.ip_address || "").trim();
  const http = x.service && x.service.http || x.http || {};
  const hostName = String(http.host || x.hostname || x.domain || "").trim();
  const port = Number(x.port || x.service && x.service.port || 0);
  let url = String(x.url || "").trim();
  if (!url && hostName && (port === 0 || port === 80 || port === 443)) {
    const h = hostName.includes(":") && !hostName.startsWith("[") ? "[" + hostName + "]" : hostName;
    url = (port === 443 ? "https://" : "http://") + h;
  }
  if (!url && ip && (port === 80 || port === 443)) {
    const h = ip.includes(":") && !ip.startsWith("[") ? "[" + ip + "]" : ip;
    url = (port === 443 ? "https://" : "http://") + h;
  }
  if (url) return {type:"service", url, ip, name:url, page_title:String(http.title || x.title || "")};
  if (ip) return {type:"ip", ip, name:ip, open_ports:port > 0 ? [{port, service:String(x.service_name || "")}] : []};
  const domain = String(hostName || x.domain || "").replace(/^\*\./, "").toLowerCase();
  return domain ? {type:"subdomain", domain, name:domain} : null;
}
for (let page = 0; page < pages; page++) {
  const response = host.http({url:base + "/api/v3/search/quake", method:"POST", headers:{"Content-Type":"application/json", "X-QuakeToken":String(cfg.api_key)}, body:{query, size, start:page * size}, timeout_ms:30000});
  if (response.status < 200 || response.status >= 300) throw new Error("Quake HTTP " + response.status);
  const data = JSON.parse(response.body);
  const rows = data.data || data.results || [];
  for (const row of rows) { const a = makeAsset(row); if (a) assets.push(a); }
  host.log("Quake page", page + 1, "assets", assets.length);
  if (!rows || rows.length < size) break;
}
export function collect() { return {assets}; }
