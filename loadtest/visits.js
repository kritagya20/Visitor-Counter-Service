// Sends visits like those of real pages.
import http from "k6/http";
import { scenario } from "k6/execution";
import { address, count, siteURL } from "./common.js";

export { handleSummary, options } from "./common.js";

const browsers = [
  "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36",
  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15",
  "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1",
  "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36",
];
const countries = ["IN", "US", "DE", "GB", "SG"];

export default function () {
  const i = scenario.iterationInTest;
  // Three visits for each address block: one new visitor who comes back twice. This stays far below every limit.
  const visitor = Math.floor(i / 3);
  // More referrers than the 100 that are stored in a day.
  const body = JSON.stringify({ referrer: `https://site-${i % 150}.example.com` });
  count(
    http.post(`${siteURL(i)}/visits`, body, {
      headers: {
        Origin: "https://load-test.example",
        "Content-Type": "text/plain;charset=UTF-8", // what a browser sends for a text
        "User-Agent": browsers[visitor % browsers.length],
        "X-Vercel-Forwarded-For": address(visitor, (i % 3) + 1),
        "X-Vercel-IP-Country": countries[visitor % countries.length],
      },
    }),
  );
}
