import { createContext, useCallback, useContext, useEffect, useMemo, useState } from "react";
import type { ReactNode } from "react";
import { api, clearToken, getToken, setToken } from "./api/client";
import type { components } from "./api/schema";

type Member = components["schemas"]["Member"];
type LoginResponse = components["schemas"]["LoginResponse"];

export type PrimaryRole = "enterprise_admin" | "admin" | "member";

export type Session = {
  member: Member;
  keys: string[];
  isAdmin: boolean;
  isEnterpriseAdmin: boolean;
  primaryRole: PrimaryRole;
};

export function roleLabel(role?: string) {
  switch (role) {
    case "enterprise_admin":
      return "企业管理员";
    case "admin":
      return "团队管理员";
    default:
      return "普通成员";
  }
}

type Ctx = {
  session: Session | null;
  booting: boolean;
  enter: (res: LoginResponse) => void;
  leave: () => void;
  refresh: () => Promise<{ ok: boolean; text: string }>;
  can: (key: string) => boolean;
  isEnterpriseAdmin: boolean;
};

const SessionCtx = createContext<Ctx>({
  session: null,
  booting: true,
  enter: () => {},
  leave: () => {},
  refresh: async () => ({ ok: true, text: "" }),
  can: () => false,
  isEnterpriseAdmin: false,
});

export function SessionProvider({ children }: { children: ReactNode }) {
  const [session, setSession] = useState<Session | null>(null);
  const [booting, setBooting] = useState<boolean>(Boolean(getToken()));

  const enter = useCallback((res: LoginResponse) => {
    if (!res.token) return;
    setToken(res.token);
    setSession({
      member: res.member ?? {},
      keys: res.permission_keys ?? [],
      isAdmin: Boolean(res.is_admin),
      isEnterpriseAdmin: Boolean(res.is_enterprise_admin),
      primaryRole: (res.primary_role as PrimaryRole) ?? "member",
    });
  }, []);

  const leave = useCallback(() => {
    clearToken();
    setSession(null);
  }, []);

  const refresh = useCallback(async () => {
    const { data, error } = await api.GET("/me/permissions");
    if (error || !data) {
      leave();
      return { ok: false, text: "登录已失效，请重新登录" };
    }
    setSession({
      member: data.member ?? {},
      keys: data.permission_keys ?? [],
      isAdmin: Boolean(data.is_admin),
      isEnterpriseAdmin: Boolean(data.is_enterprise_admin),
      primaryRole: (data.primary_role as PrimaryRole) ?? "member",
    });
    return { ok: true, text: "" };
  }, [leave]);

  useEffect(() => {
    if (!getToken()) {
      setBooting(false);
      return;
    }
    let alive = true;
    void refresh().finally(() => {
      if (alive) setBooting(false);
    });
    return () => {
      alive = false;
    };
  }, [refresh]);

  const can = useCallback((key: string) => session?.keys.includes(key) ?? false, [session]);

  const isEnterpriseAdmin = session?.isEnterpriseAdmin ?? false;
  const value = useMemo<Ctx>(() => ({ session, booting, enter, leave, refresh, can, isEnterpriseAdmin }),
    [session, booting, enter, leave, refresh, can, isEnterpriseAdmin]);

  return <SessionCtx.Provider value={value}>{children}</SessionCtx.Provider>;
}

export function useSession() {
  return useContext(SessionCtx);
}
