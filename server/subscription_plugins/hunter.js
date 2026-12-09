const cfg = host.config();
const base = String(cfg.base_url || "https://hunter.qianxin.com").replace(/\/+$/, "");
const query = String(cfg.query || "").trim();
if (!cfg.api_key || !query) throw new Error("Hunter 需要 api_key 和 query");
const size = Math.min(500, Math.max(1, Number(cfg.size) || 100));
const pages = Math.min(20, Math.max(1, Number(cfg.pages) || 1));
function queryURL(path, pairs) {
  return base + path + "?" + pairs.map(([k,v]) => encodeURIComponent(k) + "=" + encodeURIComponent(String(v))).join("&");
}
function asURL(raw) {
  let s = String(raw || "").trim();
  if (!s) return "";
  if (/^https?:\/\//i.test(s)) return s;
  if (s.startsWith("[")) return "http://" + s;
  const hostpart = s.split("/")[0];
  if ((hostpart.match(/:/g) || []).length > 1) return "http://[" + hostpart + "]" + s.slice(hostpart.length);
  return "http://" + s;
}
function mapAsset(x) {
  x = x || {};
  const raw = x.url || x.web_url || x.host || x.http_url || "";
  const ip = String(x.ip || x.ip_address || "").trim();
  if (raw) {
    const url = asURL(raw);
    return {type:"service", url, ip, name:url, page_title:String(x.web_title || x.title || "")};
  }
  if (ip) return {type:"ip", ip, name:ip};
  const domain = String(x.domain || x.hostname || "").replace(/^\*\./, "").trim().toLowerCase();
  return domain ? {type:"subdomain", domain, name:domain} : null;
}
const assets = [];
for (let page = 1; page <= pages; page++) {
  const requestURL = queryURL("/openApi/search", [["api-key", cfg.api_key], ["search", query], ["page", page], ["page_size", size], ["is_web", 3]]);
  const response = host.http({url:requestURL, method:"GET", timeout_ms:30000});
  if (response.status < 200 || response.status >= 300) throw new Error("Hunter HTTP " + response.status);
  const data = JSON.parse(response.body);
  if (data.code !== undefined && Number(data.code) !== 200 && Number(data.code) !== 0) throw new Error("Hunter 查询失败");
  const rows = data.data && (data.data.arr || data.data.items || data.data.list) || data.arr || [];
  for (const row of rows) { const a = mapAsset(row); if (a) assets.push(a); }
  host.log("Hunter page", page, "assets", assets.length);
  if (!rows || rows.length < size) break;
}
export function collect() { return assets; }
