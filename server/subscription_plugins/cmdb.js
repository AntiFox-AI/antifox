const cfg = host.config();
const base = String(cfg.base_url || "").replace(/\/+$/, "");
const path = String(cfg.api_path || "/");
if (!base) throw new Error("CMDB 需要 base_url");
function appendQuery(url, key, value) {
  return url + (url.includes("?") ? "&" : "?") + encodeURIComponent(key) + "=" + encodeURIComponent(String(value));
}
let url;
if (/^https?:\/\//i.test(path)) url = path;
else url = base + "/" + path.replace(/^\/+/, "");
const method = String(cfg.method || "GET").toUpperCase();
if (method !== "GET" && method !== "POST") throw new Error("CMDB method 仅支持 GET/POST");
const headers = Object.assign({}, cfg.headers || {});
if (cfg.token) headers.Authorization = (String(cfg.authorization_prefix || "Bearer").trim() ? String(cfg.authorization_prefix).trim() + " " : "") + String(cfg.token);
const query = String(cfg.query || "");
if (method === "GET" && query) url = appendQuery(url, "query", query);
const response = host.http({url, method, headers, body:method === "POST" ? {query} : undefined, timeout_ms:30000});
if (response.status < 200 || response.status >= 300) throw new Error("CMDB HTTP " + response.status);
const payload = JSON.parse(response.body);
function atPath(obj, pathText) {
  if (!pathText) return obj;
  for (const part of pathText.split(".")) {
    if (obj == null) return undefined;
    obj = obj[part];
  }
  return obj;
}
const source = atPath(payload, String(cfg.data_path || "data.items"));
if (!Array.isArray(source)) throw new Error("CMDB data_path 未指向数组");
const mapping = cfg.field_map || {};
const assets = source.map(row => {
  const asset = {};
  for (const target of Object.keys(mapping)) asset[target] = row[mapping[target]];
  if (!asset.type) asset.type = asset.url ? "service" : asset.ip ? "ip" : asset.domain ? "subdomain" : "";
  if (!asset.name) asset.name = asset.url || asset.domain || asset.ip || asset.app_name || "";
  return asset;
}).filter(x => x.type || x.url || x.domain || x.ip || x.app_name);
host.log("CMDB assets", assets.length);
export function collect() { return {assets}; }
