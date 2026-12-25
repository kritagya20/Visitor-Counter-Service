// Reads the totals, always from the API itself. The live service answers most reads from the edge cache.
import http from "k6/http";
import { scenario } from "k6/execution";
import { address, count, siteURL } from "./common.js";

export { handleSummary, options } from "./common.js";

export default function () {
  const i = scenario.iterationInTest;
  count(
    http.get(`${siteURL(i)}/summary`, {
      headers: {
        Origin: "https://load-test.example",
        "X-Vercel-Forwarded-For": address(i, 1), // one read for each address block
      },
    }),
  );
}
