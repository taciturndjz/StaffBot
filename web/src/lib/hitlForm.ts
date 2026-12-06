/** HITL 表单的纯函数部分：校验与默认值（与渲染分离，便于 vitest 直接测）。 */

export type FormField = {
  name: string;
  label: string;
  type: "text" | "textarea" | "select" | "boolean" | "number";
  required?: boolean;
  options?: string[];
  placeholder?: string;
  default?: unknown;
};

export type FormSchema = {
  title: string;
  description?: string;
  fields: FormField[];
};

export type FormValues = Record<string, string>;

/** 初始值：把 schema 里的 default 摊平成字符串（控件全是受控 string）。 */
export function initialValues(schema: FormSchema): FormValues {
  const out: FormValues = {};
  for (const f of schema.fields ?? []) {
    const d = f.default;
    if (d === undefined || d === null) continue;
    if (typeof d === "boolean") out[f.name] = d ? "true" : "false";
    else out[f.name] = String(d);
  }
  return out;
}

/** 逐字段校验：返回 { errors: {field: 原因} }，空对象即通过。 */
export function validateForm(schema: FormSchema, values: FormValues): Record<string, string> {
  const errors: Record<string, string> = {};
  for (const f of schema.fields ?? []) {
    const raw = (values[f.name] ?? "").trim();
    const empty = raw === "";
    if (empty) {
      if (f.required) errors[f.name] = `${f.label} 为必填`;
      continue;
    }
    if (f.type === "select") {
      // 后端会再校验一次；前端拦明显越界，避免白跑一次提交把 pending 弄脏。
      if (!(f.options ?? []).includes(raw)) errors[f.name] = `${f.label} 不在可选项内`;
    } else if (f.type === "number") {
      if (!Number.isFinite(Number(raw))) errors[f.name] = `${f.label} 必须是数字`;
    }
  }
  return errors;
}

/** 提交载荷：只带非空值，boolean 归一化成 true/false。 */
export function toSubmitJson(schema: FormSchema, values: FormValues): string {
  const out: Record<string, unknown> = {};
  for (const f of schema.fields ?? []) {
    const raw = (values[f.name] ?? "").trim();
    if (raw === "") continue;
    out[f.name] = f.type === "boolean" ? raw === "true" : f.type === "number" ? Number(raw) : raw;
  }
  return JSON.stringify(out);
}

/**
 * 从挂起事件里挑出 form schema。
 * 卡片 payload 可能缺失/形状不对（历史数据、IM 转发）→ 返回 null 让 UI 退化到纯文本，
 * 不猜字段（猜错了用户会被要求填根本不存在的字段）。
 */
export function parseFormSchema(payload: unknown): FormSchema | null {
  if (!payload || typeof payload !== "object") return null;
  const p = payload as Partial<FormSchema>;
  if (!Array.isArray(p.fields) || p.fields.length === 0) return null;
  const fields = p.fields.filter(
    (f): f is FormField =>
      !!f && typeof f === "object" && typeof (f as FormField).name === "string" && typeof (f as FormField).label === "string",
  );
  if (fields.length === 0) return null;
  return { title: typeof p.title === "string" ? p.title : "请填写表单", description: p.description, fields };
}
