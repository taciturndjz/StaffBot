import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Md } from "./markdown";

describe("Md", () => {
  it("渲染标题/粗体/列表", () => {
    const { container } = render(<Md text={"# 标题\n\n**粗体**\n\n- 一\n- 二"} />);
    expect(container.querySelector("h1")?.textContent).toBe("标题");
    expect(container.querySelector("strong")?.textContent).toBe("粗体");
    expect(container.querySelectorAll("li").length).toBe(2);
  });

  it("GFM 表格与代码块", () => {
    const { container } = render(<Md text={"| a | b |\n| - | - |\n| 1 | 2 |\n\n```sh\nls\n```"} />);
    expect(container.querySelectorAll("th").length).toBe(2);
    expect(container.querySelectorAll("td").length).toBe(2);
    expect(container.querySelector("pre code")?.textContent?.trim()).toBe("ls");
  });

  it("模型输出里的裸 HTML 不执行", () => {
    const { container } = render(<Md text={'<script>x</script><b>粗</b>'} />);
    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector("b")).toBeNull();
  });
});
