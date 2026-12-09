// Custom plugin ES module contract. The host injects `host` and executes the
// exported collect hook. No eval, Function constructor or imports are allowed.
export function collect() {
  const cfg = host.config();
  // Example: return host.http({url: cfg.url}).then(r => JSON.parse(r.body));
  // A result may be an asset array or an object containing `assets`.
  host.log("custom collector ready");
  return [];
}
