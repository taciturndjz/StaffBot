import { useMemo, useState } from "react";
import { initialValues, toSubmitJson, validateForm, type FormSchema, type FormValues } from "../lib/hitlForm";

/**
 * HITL 表单卡：按 FormSchema 渲染控件并提交。
 *
 * 为什么不用表单库：五种控件各十行受控代码足够，引库换来的是重复的 state 同步。
 * 校验走 lib/hitlForm 的纯函数（可被 vitest 直接覆盖，不依赖 DOM）。
 */
export function HitlFormCard({
  schema,
  submitting,
  onSubmit,
}: {
  schema: FormSchema;
  submitting?: boolean;
  onSubmit: (json: string) => void;
}) {
  const [values, setValues] = useState<FormValues>(() => initialValues(schema));
  const errors = useMemo(() => validateForm(schema, values), [schema, values]);
  const dirty = Object.keys(errors).length > 0;

  const set = (name: string, v: string) => setValues((prev) => ({ ...prev, [name]: v }));

  return (
    <div className="hitl-form">
      <div className="hitl-form-title">{schema.title}</div>
      {schema.description ? <div className="hitl-form-desc">{schema.description}</div> : null}
      {schema.fields.map((f) => (
        <label className="hitl-field" key={f.name}>
          <span className="hitl-label">
            {f.label}
            {f.required ? <b className="hitl-req">*</b> : null}
          </span>
          {f.type === "textarea" ? (
            <textarea
              className="hitl-input"
              rows={3}
              placeholder={f.placeholder}
              value={values[f.name] ?? ""}
              onChange={(e) => set(f.name, e.target.value)}
            />
          ) : f.type === "select" ? (
            <select
              className="hitl-input"
              value={values[f.name] ?? ""}
              onChange={(e) => set(f.name, e.target.value)}
            >
              <option value="">请选择…</option>
              {(f.options ?? []).map((o) => (
                <option key={o} value={o}>
                  {o}
                </option>
              ))}
            </select>
          ) : f.type === "boolean" ? (
            <input
              type="checkbox"
              checked={values[f.name] === "true"}
              onChange={(e) => set(f.name, e.target.checked ? "true" : "false")}
            />
          ) : f.type === "number" ? (
            <input
              className="hitl-input"
              type="number"
              placeholder={f.placeholder}
              value={values[f.name] ?? ""}
              onChange={(e) => set(f.name, e.target.value)}
            />
          ) : (
            <input
              className="hitl-input"
              placeholder={f.placeholder}
              value={values[f.name] ?? ""}
              onChange={(e) => set(f.name, e.target.value)}
            />
          )}
          {errors[f.name] ? <span className="hitl-err">{errors[f.name]}</span> : null}
        </label>
      ))}
      <button
        className="btn primary"
        type="button"
        disabled={submitting || dirty}
        title={dirty ? "请先补全必填项" : ""}
        onClick={() => onSubmit(toSubmitJson(schema, values))}
      >
        {submitting ? "提交中…" : "提交"}
      </button>
    </div>
  );
}
