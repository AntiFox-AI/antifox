const cfg = host.config();
const base = String(cfg.base_url || "https://fofa.info").replace(/\/+$/, "");
const query = String(cfg.query || "").trim();
if (!cfg.email || !cfg.api_key || !query) throw new Error("FOFA 需要 email、api_key 和 query");
const size = Math.min(1000, Math.max(1, Number(cfg.size) || 100));
const pages = Math.min(20, Math.max(1, Number(cfg.pages) || 1));
const fields = String(cfg.fields || "host,ip,port,title,domain").split(",").map(x => x.trim()).filter(Boolean);
const b64 = host.base64(query);
const assets = [];
function queryURL(path, pairs) {
  return base + path + "?" + pairs.map(([k,v]) => encodeURIComponent(k) + "=" + encodeURIComponent(String(v))).join("&");
}
function makeURL(raw) {
  let s = String(raw || "").trim();
  if (!s) return "";
  if (/^https?:\/\//i.test(s)) return s;
  if (s.startsWith("[")) return "http://" + s;
  const first = s.split("/")[0];
  if ((first.match(/:/g) || []).length > 1) return "http://[" + first + "]" + s.slice(first.length);
  return "http://" + s;
}
function asset(row) {
  const x = {};
  if (Array.isArray(row)) fields.forEach((f, i) => x[f] = row[i]);
  else Object.assign(x, row || {});
  const raw = x.host || x.url || x.urlhost || "";
  const ip = String(x.ip || "").trim();
  const url = makeURL(raw);
  if (url) return {type:"service", url, ip, name:url, page_title:String(x.title || x.page_title || ""), service_name:"http"};
  if (ip) return {type:"ip", ip, name:ip};
  const domain = String(x.domain || "").replace(/^\*\./, "").trim().toLowerCase();
  if (domain) return {type:"subdomain", domain, name:domain};
  return null;
}
for (let page = 1; page <= pages; page++) {
  const requestURL = queryURL("/api/v1/search/all", [["email", cfg.email], ["key", cfg.api_key], ["qbase64", b64], ["fields", fields.join(",")], ["size", size], ["page", page]]);
  const response = host.http({url:requestURL, method:"GET", timeout_ms:30000});
  if (response.status < 200 || response.status >= 300) throw new Error("FOFA HTTP " + response.status);
  const data = JSON.parse(response.body);
  if (data.error) throw new Error("FOFA 查询失败");
  for (const row of (data.results || [])) {
    const value = asset(row);
    if (value) assets.push(value);
  }
  host.log("FOFA page", page, "assets", assets.length);
  if (!data.results || data.results.length < size) break;
}
export function collect() { return {assets}; }
