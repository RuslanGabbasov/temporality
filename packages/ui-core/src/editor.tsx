/**
 * Редактор артефактов (§6.5 плана UX): общий набор плагинов MDXEditor для
 * web и desktop. Сохранность round-trip — жёсткое требование: навыки и агенты
 * читают сохранённый текст, поэтому редактор markdown-нативный, код-блоки
 * (```presentation / ```mermaid / любой язык) остаются дословными блоками
 * CodeMirror, а исходник markdown — в один переключатель (diffSourcePlugin).
 * Набор экспортирован, а не встроен: его же покрывает тест mdxroundtrip.
 */

import {
  headingsPlugin,
  listsPlugin,
  linkPlugin,
  linkDialogPlugin,
  tablePlugin,
  thematicBreakPlugin,
  quotePlugin,
  markdownShortcutPlugin,
  codeBlockPlugin,
  codeMirrorPlugin,
  diffSourcePlugin,
  toolbarPlugin,
  UndoRedo,
  BlockTypeSelect,
  BoldItalicUnderlineToggles,
  CodeToggle,
  InsertTable,
  InsertThematicBreak,
  ListsToggle,
  CreateLink,
  InsertCodeBlock,
  ConditionalContents,
  ChangeCodeMirrorLanguage,
  DiffSourceToggleWrapper,
} from "@mdxeditor/editor";

// withToolbar=false снимает только панель инструментов — jsdom не может
// смонтировать CodeMirror-виджеты панели, а тест сохранности документа
// проверяет round-trip текста, а не хром.
export function artifactEditorPlugins(withToolbar = true) {
  const plugins = [
    headingsPlugin(),
    listsPlugin(),
    linkPlugin(),
    linkDialogPlugin(),
    tablePlugin(),
    thematicBreakPlugin(),
    // Без quotePlugin любая `> цитата` в теле артефакта — неизвестный узел
    // mdast: mdxeditor глотает UnrecognizedMarkdownConstructError, отдаёт
    // сырой markdown обратно и проваливается в error UI — документ становится
    // навсегда нередактируемым («Parsing of the following markdown structure
    // failed: {"type":"blockquote"}»).
    quotePlugin(),
    markdownShortcutPlugin(),
    codeBlockPlugin({ defaultCodeBlockLanguage: "md" }),
    codeMirrorPlugin({
      codeBlockLanguages: {
        md: "markdown",
        text: "text",
        js: "JavaScript",
        ts: "TypeScript",
        go: "Go",
        sql: "SQL",
        bash: "Bash",
        json: "JSON",
        yaml: "YAML",
        mermaid: "mermaid",
        presentation: "presentation",
      },
    }),
    diffSourcePlugin({ viewMode: "rich-text", diffMarkdown: "" }),
  ];
  if (withToolbar) {
    plugins.push(
      toolbarPlugin({
        // ChangeCodeMirrorLanguage рендерится только при фокусе на код-блоке
        // (ConditionalContents) — вне этого условия он читает null-узел и
        // роняет весь редактор («rootNode of null» на первом клике «Изменить»).
        toolbarContents: () => (
          <DiffSourceToggleWrapper>
            <UndoRedo />
            <BlockTypeSelect />
            <BoldItalicUnderlineToggles />
            <CodeToggle />
            <InsertCodeBlock />
            <ListsToggle />
            <CreateLink />
            <InsertTable />
            <InsertThematicBreak />
            <ConditionalContents
              options={[
                {
                  when: (editor) => editor?.editorType === "codeblock",
                  contents: () => <ChangeCodeMirrorLanguage />,
                },
              ]}
            />
          </DiffSourceToggleWrapper>
        ),
      }),
    );
  }
  return plugins;
}
