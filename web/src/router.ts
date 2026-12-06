import { useCallback, useEffect, useRef, useState } from "react";
import { fromHash, toHash, type Page } from "./route-path";

export type { From, Page } from "./route-path";
export { fromHash, normalizePath, toHash } from "./route-path";

/** 极简 hash 路由：刷新/直达/前进后退都可用，不引入 router 依赖。 */
export function useRoute(): { page: Page; go: (p: Page) => void } {
  const [page, setPage] = useState<Page>(() => fromHash(window.location.hash));
  const last = useRef(toHash(page));

  useEffect(() => {
    const onHash = () => {
      const next = fromHash(window.location.hash);
      const canonical = toHash(next);
      last.current = canonical;
      setPage(next);
      // 任何非规范写法（旧短链、大写、重复斜杠、尾斜杠、未知路径）都在地址栏里纠正，
      // 避免用户复制到一个"草率"的 URL 再分享出去。
      if (window.location.hash !== canonical) {
        window.history.replaceState(null, "", canonical);
      }
    };
    window.addEventListener("hashchange", onHash);
    if (!window.location.hash) window.history.replaceState(null, "", "#/agents");
    else onHash();
    return () => window.removeEventListener("hashchange", onHash);
  }, []);

  const go = useCallback((p: Page) => {
    const next = toHash(p);
    if (next === last.current) {
      setPage(p);
      return;
    }
    last.current = next;
    window.location.hash = next;
  }, []);

  return { page, go };
}
