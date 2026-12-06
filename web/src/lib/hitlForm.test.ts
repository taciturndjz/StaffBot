import { describe, expect, it } from "vitest";
import { initialValues, parseFormSchema, toSubmitJson, validateForm, type FormSchema } from "./hitlForm";

const schema: FormSchema = {
  title: "发布确认",
  fields: [
    { name: "env", label: "环境", type: "select", required: true, options: ["测试", "生产"] },
    { name: "count", label: "副本数", type: "number", required: true, default: 2 },
    { name: "dry", label: "先演练", type: "boolean", default: true },
    { name: "note", label: "备注", type: "textarea" },
  ],
};

describe("initialValues", () => {
  it("把 default 摊平（number/boolean 都变字符串）", () => {
    expect(initialValues(schema)).toEqual({ count: "2", dry: "true" });
  });
});

describe("validateForm", () => {
  it("缺必填 → 逐字段报原因", () => {
    const errors = validateForm(schema, {});
    expect(errors.env).toContain("必填");
    expect(errors.count).toContain("必填");
    expect(errors.note).toBeUndefined(); // 非必填不报
  });

  it("select 越界 → 拒绝", () => {
    const errors = validateForm(schema, { env: "火星", count: "1" });
    expect(errors.env).toContain("可选项");
  });

  it("number 非数字 → 拒绝", () => {
    const errors = validateForm(schema, { env: "生产", count: "三个" });
    expect(errors.count).toContain("数字");
  });

  it("合法输入 → 无错误", () => {
    expect(validateForm(schema, { env: "生产", count: "3" })).toEqual({});
  });
});

describe("toSubmitJson", () => {
  it("只带非空值，number 转数字、boolean 转布尔", () => {
    const json = toSubmitJson(schema, { env: "生产", count: "3", dry: "false", note: "  " });
    expect(JSON.parse(json)).toEqual({ env: "生产", count: 3, dry: false });
  });

  it("空表单 → 空对象（服务端按缺必填拒绝，不会静默成功）", () => {
    expect(JSON.parse(toSubmitJson(schema, {}))).toEqual({});
  });
});

describe("parseFormSchema", () => {
  it("正常 payload 解析成功", () => {
    const s = parseFormSchema({ title: "t", fields: [{ name: "a", label: "A", type: "text" }] });
    expect(s?.fields).toHaveLength(1);
  });

  it("缺 fields / 形状不对 → null（不猜字段）", () => {
    expect(parseFormSchema(null)).toBeNull();
    expect(parseFormSchema({})).toBeNull();
    expect(parseFormSchema({ fields: [] })).toBeNull();
    expect(parseFormSchema({ fields: [{ label: "缺 name" }] })).toBeNull();
  });
});
