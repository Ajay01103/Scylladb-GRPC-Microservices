// Subpath exports of @yoopta/themes-shadcn ship without type declarations in
// package.json "exports". Declare them as any so the local theme wrapper can
// import plugin UIs without pulling the root entry (which injects global CSS).
declare module "@yoopta/themes-shadcn/accordion" {
  export const AccordionUI: any
}
declare module "@yoopta/themes-shadcn/blockquote" {
  export const BlockquoteUI: any
}
declare module "@yoopta/themes-shadcn/callout" {
  export const CalloutUI: any
}
declare module "@yoopta/themes-shadcn/carousel" {
  export const CarouselUI: any
}
declare module "@yoopta/themes-shadcn/code" {
  export const CodeUI: any
}
declare module "@yoopta/themes-shadcn/code-group" {
  export const CodeGroupUI: any
}
declare module "@yoopta/themes-shadcn/divider" {
  export const DividerUI: any
}
declare module "@yoopta/themes-shadcn/embed" {
  export const EmbedUI: any
}
declare module "@yoopta/themes-shadcn/file" {
  export const FileUI: any
}
declare module "@yoopta/themes-shadcn/headings" {
  export const HeadingsUI: any
}
declare module "@yoopta/themes-shadcn/image" {
  export const ImageUI: any
}
declare module "@yoopta/themes-shadcn/link" {
  export const LinkUI: any
}
declare module "@yoopta/themes-shadcn/lists" {
  export const ListsUI: any
}
declare module "@yoopta/themes-shadcn/math" {
  export const MathBlockUI: any
  export const MathInlineUI: any
}
declare module "@yoopta/themes-shadcn/mention" {
  export const MentionUI: any
  export const MentionDropdown: any
}
declare module "@yoopta/themes-shadcn/emoji" {
  export const EmojiDropdown: any
}
declare module "@yoopta/themes-shadcn/paragraph" {
  export const ParagraphUI: any
}
declare module "@yoopta/themes-shadcn/steps" {
  export const StepsUI: any
}
declare module "@yoopta/themes-shadcn/table" {
  export const TableUI: any
}
declare module "@yoopta/themes-shadcn/table-of-contents" {
  export const TableOfContentsUI: any
}
declare module "@yoopta/themes-shadcn/tabs" {
  export const TabsUI: any
}
declare module "@yoopta/themes-shadcn/video" {
  export const VideoUI: any
}
