// Shared by the load scripts. run.sh starts them and sets the variables.
import { check } from "k6";
import { Counter } from "k6/metrics";

const urls = __ENV.URLS.split(",");
for (const url of urls) {
  // Load may only ever reach a copy on this computer.
  if (!/^http:\/\/(localhost|127\.0\.0\.1):\d+$/.test(url)) throw new Error("only this computer may be tested");
}

const rate = Number(__ENV.RATE);
// Users are ready before the run. They are all busy only when answers take a second or longer.
const users = Math.max(20, rate);
const answered = new Counter("answered");

export const options = {
  scenarios: {
    load: {
      executor: "constant-arrival-rate",
      rate,
      duration: __ENV.DURATION,
      preAllocatedVUs: users,
    },
  },
  thresholds: {
    http_req_duration: ["p(95)<300"],
    http_req_failed: ["rate==0"],
    dropped_iterations: ["count==0"],
  },
  maxRedirects: 0,
  summaryTrendStats: ["med", "p(95)", "max"],
};

// Several copies of the API take turns.
export function siteURL(i) {
  return `${urls[i % urls.length]}/v1/sites/load-test`;
}

// address returns an address in the IPv6 block with this number. The API limits each block. RUN keeps the blocks
// of one run apart from those of the run before.
export function address(block, host) {
  const hex = (n) => n.toString(16);
  return `2001:db8:${hex(Number(__ENV.RUN) * 256 + Math.floor(block / 65536))}:${hex(block % 65536)}::${hex(host)}`;
}

export function count(response) {
  if (check(response, { "status is 200": (r) => r.status === 200 })) answered.add(1);
}

// handleSummary prints one line, and leaves the number of answers for run.sh.
export function handleSummary({ metrics }) {
  const value = (name, key) => (metrics[name] ? metrics[name].values[key] : 0);
  const ms = (key) => `${value("http_req_duration", key).toFixed(1)} ms`;
  const failed = Object.values(metrics).some((m) => Object.values(m.thresholds || {}).some((t) => !t.ok));
  const dropped = value("dropped_iterations", "count");
  let line = `${rate}/s for ${__ENV.DURATION}: ${value("answered", "count")} answered, median ${ms("med")}, 95% under ${ms("p(95)")}, slowest ${ms("max")}, ${value("http_req_failed", "passes")} failed, ${dropped} dropped`;
  if (dropped > 0) {
    line += value("vus", "max") >= users ? " (service too slow: all users were waiting)" : " (k6 or this computer too slow)";
  }
  return {
    stdout: `${line} - ${failed ? "FAIL" : "pass"}\n`,
    [__ENV.ANSWERED]: String(value("answered", "count")),
  };
}
