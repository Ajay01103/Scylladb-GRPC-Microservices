import type { YooptaPlugin } from "@yoopta/editor"
import { AccordionUI } from "@yoopta/themes-shadcn/accordion"
import { BlockquoteUI } from "@yoopta/themes-shadcn/blockquote"
import { CalloutUI } from "@yoopta/themes-shadcn/callout"
import { CarouselUI } from "@yoopta/themes-shadcn/carousel"
import { CodeUI } from "@yoopta/themes-shadcn/code"
import { CodeGroupUI } from "@yoopta/themes-shadcn/code-group"
import { DividerUI } from "@yoopta/themes-shadcn/divider"
import { EmbedUI } from "@yoopta/themes-shadcn/embed"
import { FileUI } from "@yoopta/themes-shadcn/file"
import { HeadingsUI } from "@yoopta/themes-shadcn/headings"
import { ImageUI } from "@yoopta/themes-shadcn/image"
import { LinkUI } from "@yoopta/themes-shadcn/link"
import { ListsUI } from "@yoopta/themes-shadcn/lists"
import { MathBlockUI, MathInlineUI } from "@yoopta/themes-shadcn/math"
import { MentionUI } from "@yoopta/themes-shadcn/mention"
import { ParagraphUI } from "@yoopta/themes-shadcn/paragraph"
import { StepsUI } from "@yoopta/themes-shadcn/steps"
import { TableUI } from "@yoopta/themes-shadcn/table"
import { TableOfContentsUI } from "@yoopta/themes-shadcn/table-of-contents"
import { TabsUI } from "@yoopta/themes-shadcn/tabs"
import { VideoUI } from "@yoopta/themes-shadcn/video"

type PluginExtensions = Record<
  string,
  {
    injectElementsFromPlugins?: YooptaPlugin<any, any>[]
    events?: any
    options?: any
    elements?: any
  }
>

const THEME_UI: Record<string, any> = {
  Accordion: AccordionUI,
  Paragraph: ParagraphUI,
  Blockquote: BlockquoteUI,
  Callout: CalloutUI,
  Table: TableUI,
  TableOfContents: TableOfContentsUI,
  Link: LinkUI,
  HeadingOne: HeadingsUI.HeadingOne,
  HeadingTwo: HeadingsUI.HeadingTwo,
  HeadingThree: HeadingsUI.HeadingThree,
  BulletedList: ListsUI.BulletedList,
  NumberedList: ListsUI.NumberedList,
  TodoList: ListsUI.TodoList,
  Image: ImageUI,
  Video: VideoUI,
  Code: CodeUI,
  Tabs: TabsUI,
  CodeGroup: CodeGroupUI,
  Steps: StepsUI,
  Carousel: CarouselUI,
  Divider: DividerUI,
  Embed: EmbedUI,
  File: FileUI,
  Mention: MentionUI,
  MathInline: MathInlineUI,
  MathBlock: MathBlockUI,
}

/**
 * Local copy of `applyTheme` from `@yoopta/themes-shadcn`.
 *
 * The package's root entry injects a complete unlayered Tailwind stylesheet at
 * runtime (including `.hidden { display: none }`, `.flex`, ...). Unlayered CSS
 * beats our layered Tailwind v4 utilities, so importing the root entry hides
 * the dashboard sidebar (`hidden md:block`) as soon as the editor loads.
 * Importing the individual UI subpaths keeps the block styling without the
 * global CSS injection.
 */
export function applyTheme(plugins: YooptaPlugin<any, any>[], extensions?: PluginExtensions) {
  return plugins.map((plugin) => {
    const type = plugin.getPlugin.type
    const ui = THEME_UI[type]
    if (!ui) return plugin
    const extension = extensions?.[type]
    const elements = extension?.elements ?? ui
    return plugin.extend({
      elements,
      ...(extension && {
        injectElementsFromPlugins: extension.injectElementsFromPlugins,
        events: extension.events,
        options: extension.options,
      }),
    })
  })
}
