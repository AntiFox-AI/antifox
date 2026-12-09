const cfg = host.config();
const base = String(cfg.base_url || "https://search.censys.io").replace(/\/+$/, "");
const query = String(cfg.query || "").trim();
if (!cfg.api_id || !cfg.api_secret || !query) throw new Error("Censys 需要 api_id、api_secret 和 query");
const size = Math.min(100, Math.max(1, Number(cfg.size) || 100));
const pages = Math.min(20, Math.max(1, Number(cfg.pages) || 1));
const assets = [];
function mapHost(x) {
  x = x || {};
  const ip = String(x.ip || "").trim();
  const services = x.services || [];
  const first = services[0] || {};
  const port = Number(first.port || 0);
  const domain = String((x.dns && (x.dns.reverse_dns && x.dns.reverse_dns.names && x.dns.reverse_dns.names[0])) || x.name || "").replace(/^\*\./, "").trim();
  if (port === 80 || port === 443) {
    const h = domain || ip;
    if (h) {
      const url = (port === 443 ? "https://" : "http://") + (h.includes(":") && !h.startsWith("[") ? "[" + h + "]" : h);
      return {type:"service", url, ip, name:url, service_name:String(first.service_name || "http")};
    }
  }
  if (ip) return {type:"ip", ip, name:ip, open_ports:services.map(s => ({port:Number(s.port || 0), service:String(s.service_name || "")})).filter(p => p.port > 0)};
  return domain ? {type:"subdomain", domain:domain.toLowerCase(), name:domain.toLowerCase()} : null;
}
for (let page = 1; page <= pages; page++) {
  const response = host.http({url:base + "/api/v2/hosts/search", method:"POST", headers:{"Content-Type":"application/json", "Authorization":"Basic " + host.base64(String(cfg.api_id) + ":" + String(cfg.api_secret))}, body:{q:query, per_page:size, page}, timeout_ms:30000});
  if (response.status < 200 || response.status >= 300) throw new Error("Censys HTTP " + response.status);
  const data = JSON.parse(response.body);
  const rows = data.result && (data.result.hits || data.result.results) || data.hits || [];
  for (const row of rows) { const a = mapHost(row); if (a) assets.push(a); }
  host.log("Censys page", page, "assets", assets.length);
  if (!rows || rows.length < size) break;
}
export function collect() { return assets; }
