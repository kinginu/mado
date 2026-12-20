// One import point for Preact, its hooks and htm (vendored, see vendor/VENDOR.md).
import { h, render, Fragment, createContext } from "./vendor/preact.module.js";
import {
  useState, useEffect, useLayoutEffect, useRef, useMemo, useCallback, useContext, useReducer,
} from "./vendor/hooks.module.js";
import htm from "./vendor/htm.module.js";

export const html = htm.bind(h);
export {
  h, render, Fragment, createContext,
  useState, useEffect, useLayoutEffect, useRef, useMemo, useCallback, useContext, useReducer,
};

/** True while the window is visible and has focus. */
export function useWindowFocus() {
  const now = () => !document.hidden && document.hasFocus();
  const [on, setOn] = useState(now());
  useEffect(() => {
    const f = () => setOn(now());
    window.addEventListener("focus", f); window.addEventListener("blur", f); document.addEventListener("visibilitychange", f);
    return () => { window.removeEventListener("focus", f); window.removeEventListener("blur", f); document.removeEventListener("visibilitychange", f); };
  }, []);
  return on;
}
