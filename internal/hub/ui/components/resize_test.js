// Checks of resize.js's width rules. Run in a browser by importing this module and calling
// run() → [{name, ok, detail}].
import { clampWidth, readWidth } from "./resize.js";

export function run() {
  /** @type {{name: string, ok: boolean, detail?: string}[]} */
  const out = [];
  const check = (/** @type {string} */ name, /** @type {boolean} */ ok, /** @type {string} */ detail = "") => out.push({ name, ok, detail });
  check("inside the range", clampWidth(333.4, 200, 600) === 333);
  check("below min", clampWidth(10, 200, 600) === 200);
  check("above max", clampWidth(9999, 200, 600) === 600);
  check("a stored string", clampWidth("420", 200, 600) === 420);
  check("junk is null", clampWidth("wide", 200, 600) === null && clampWidth(null, 200, 600) === null && clampWidth(NaN, 200, 600) === null);
  const k = "mado.width.test";
  localStorage.removeItem(k);
  check("nothing stored", readWidth(k, 200, 600) === null);
  localStorage.setItem(k, "5000");
  check("a stored width is clamped", readWidth(k, 200, 600) === 600, String(readWidth(k, 200, 600)));
  localStorage.setItem(k, "abc");
  check("a broken stored width is ignored", readWidth(k, 200, 600) === null);
  localStorage.removeItem(k);
  return out;
}
