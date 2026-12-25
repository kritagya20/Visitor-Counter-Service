// Reads the statistics of the longest range that the API allows: a year.
import http from "k6/http";
import { scenario } from "k6/execution";
import { address, count, siteURL } from "./common.js";

export { handleSummary, options } from "./common.js";

const day = 24 * 60 * 60 * 1000;
const inIndia = Date.now() + 5.5 * 60 * 60 * 1000;
const to = new Date(inIndia).toISOString().slice(0, 10);
const from = new Date(inIndia - 364 * day).toISOString().slice(0, 10);

export default function () {
  const i = scenario.iterationInTest;
  count(
    http.get(`${siteURL(i)}/stats?from=${from}&to=${to}`, {
      headers: {
        Origin: "https://load-test.example",
        "X-Vercel-Forwarded-For": address(i, 1), // one read for each address block; the limit is 5 a minute
      },
    }),
  );
}
