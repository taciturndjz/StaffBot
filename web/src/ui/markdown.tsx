import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";

/**
 * Markdown 渲染（模型回答 / 文档正文共用）。
 *
 * 安全性：react-markdown 不产生 innerHTML，模型输出里的 HTML 一律当普通文本丢弃
 * （没有开 rehype-raw），所以不需要额外的 sanitizer —— 这是选它而不是
 * marked + dangerouslySetInnerHTML 的唯一理由。
 *
 * 样式在 portal.css 的 `.md` 块里（自研设计系统，不引 Tailwind/prose 插件）。
 */
export function Md({ text, className }: { text: string; className?: string }) {
  return (
    <div className={"md" + (className ? " " + className : "")}>
      <Markdown remarkPlugins={[remarkGfm]}>{text}</Markdown>
    </div>
  );
}
