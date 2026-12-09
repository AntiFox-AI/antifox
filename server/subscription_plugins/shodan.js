const cfg = host.config();
const base = String(cfg.base_url || "https://api.shodan.io").replace(/\/+$/, "");
const query = String(cfg.query || "").trim();
if (!cfg.api_key || !query) throw new Error("Shodan 需要 api_key 和 query");
const pages = Math.min(20, Math.max(1, Number(cfg.pages) || 1));
const assets = [];
function queryURL(path, pairs) {
  return base + path + "?" + pairs.map(([k,v]) => encodeURIComponent(k) + "=" + encodeURIComponent(String(v))).join("&");
}
function mapBanner(x) {
  x = x || {};
  const ip = String(x.ip_str || x.ip || "").trim();
  const port = Number(x.port || 0);
  const http = x.http || {};
  const names = x.hostnames || x.domains || [];
  const domain = String(names[0] || "").replace(/^\*\./, "").trim();
  let url = "";
  if (port === 80 || port === 443) {
    const h = domain || ip;
    if (h) url = (port === 443 ? "https://" : "http://") + (h.includes(":") && !h.startsWith("[") ? "[" + h + "]" : h);
  } else if (http.host) {
    const h = String(http.host).includes(":") && !String(http.host).startsWith("[") ? "[" + http.host + "]" : String(http.host);
    url = "http://" + h + (port ? ":" + port : "");
  }
  const service = String(x.product || x.transport || "").toLowerCase();
  if (url) return {type:"service", url, ip, name:url, page_title:String(http.title || ""), service_name:service};
  if (ip) return {type:"ip", ip, name:ip, open_ports:port > 0 ? [{port, service}] : [], bound_domains:names};
  return domain ? {type:"subdomain", domain:domain.toLowerCase(), name:domain.toLowerCase()} : null;
}
for (let page = 1; page <= pages; page++) {
  const requestURL = queryURL("/shodan/host/search", [["key", cfg.api_key], ["query", query], ["page", page]]);
  const response = host.http({url:requestURL, method:"GET", timeout_ms:30000});
  if (response.status < 200 || response.status >= 300) throw new Error("Shodan HTTP " + response.status);
  const data = JSON.parse(response.body);
  const rows = data.matches || [];
  for (const row of rows) { const a = mapBanner(row); if (a) assets.push(a); }
  host.log("Shodan page", page, "assets", assets.length);
  if (!rows || rows.length < 100) break;
}
export function collect() { return {assets}; }
