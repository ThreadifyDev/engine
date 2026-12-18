import CodeMirror from '@uiw/react-codemirror';
import { Decoration, EditorView, ViewPlugin } from '@codemirror/view';
import { javascript } from '@codemirror/lang-javascript';
import { HighlightStyle, syntaxHighlighting } from '@codemirror/language';
import { tags } from '@lezer/highlight';
import { useCallback, useEffect, useMemo, useRef } from 'react';

const codeColors = HighlightStyle.define([
  { tag: tags.keyword, color: '#7c3aed' },
  { tag: tags.string, color: '#167044' },
  { tag: [tags.number, tags.bool, tags.null], color: '#b45309' },
  { tag: tags.comment, color: '#64748b', fontStyle: 'italic' },
  { tag: tags.function(tags.variableName), color: '#0369a1' },
  { tag: tags.typeName, color: '#9d174d' },
  { tag: tags.propertyName, color: '#334155' },
]);

interface RulebookEditorProps {
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  height?: string;
  readOnly?: boolean;
  appearance?: 'default' | 'soft' | 'chat';
  ariaLabel?: string;
  wrapLines?: boolean;
  highlightLine?: number;
}

const highlightedLineDeco = Decoration.line({ class: 'cm-highlighted-rule-line' });

function highlightLineExtension(lineNumber?: number) {
  if (!lineNumber || lineNumber < 1) return [];
  return [
    ViewPlugin.fromClass(class {
      decorations;
      constructor(view: EditorView) {
        this.decorations = this.build(view);
      }
      update(update: { docChanged: boolean; view: EditorView }) {
        if (update.docChanged) this.decorations = this.build(update.view);
      }
      build(view: EditorView) {
        if (lineNumber > view.state.doc.lines) return Decoration.none;
        const line = view.state.doc.line(lineNumber);
        return Decoration.set([highlightedLineDeco.range(line.from)]);
      }
    }, { decorations: v => v.decorations }),
    EditorView.baseTheme({
      '.cm-highlighted-rule-line': {
        backgroundColor: '#fef08a',
        boxShadow: 'inset 3px 0 0 #ca8a04',
      },
    }),
  ];
}

export default function RulebookEditor({
  value,
  onChange,
  placeholder = 'import { rulebook, buildRule } from "@threadify/rules";',
  height = '400px',
  readOnly = false,
  appearance = 'default',
  ariaLabel = 'Rulebook source',
  wrapLines = true,
  highlightLine,
}: RulebookEditorProps) {
  const viewRef = useRef<EditorView | null>(null);
  const scrollToHighlight = useCallback((view: EditorView | null, targetLine?: number) => {
    if (!view || !targetLine || targetLine < 1 || targetLine > view.state.doc.lines) return;
    const line = view.state.doc.line(targetLine);
    requestAnimationFrame(() => {
      view.dispatch({
        selection: { anchor: line.from },
        effects: EditorView.scrollIntoView(line.from, { y: 'center' }),
      });
    });
  }, []);
  useEffect(() => {
    scrollToHighlight(viewRef.current, highlightLine);
  }, [highlightLine, value, scrollToHighlight]);
  const extensions = useMemo(() => [
    javascript({ typescript: true }),
    syntaxHighlighting(codeColors),
    ...(wrapLines ? [EditorView.lineWrapping] : []),
    ...highlightLineExtension(highlightLine),
    EditorView.contentAttributes.of({ 'aria-label': ariaLabel, spellcheck: 'false' }),
    ...(appearance !== 'default' ? [EditorView.theme({
      '&': { backgroundColor: '#fff', color: '#1e293b' },
      '&.cm-focused': { outline: 'none' },
      '.cm-scroller': { fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace', lineHeight: '1.7', overflow: 'auto' },
      '.cm-content': { padding: appearance === 'chat' ? '10px 0' : '20px 0' },
      '.cm-line': { padding: appearance === 'chat' ? '0 10px' : '0 16px' },
      '.cm-gutters': { backgroundColor: '#f8fafc', color: '#94a3b8', border: 'none', padding: '0 4px' },
      '.cm-activeLine, .cm-activeLineGutter': { backgroundColor: '#f1f5f9' },
      '.cm-cursor': { borderLeftColor: '#334155' },
    })] : []),
  ], [appearance, ariaLabel, wrapLines, highlightLine]);
  return (
    <div className={appearance === 'default' ? 'border-2 border-black' : 'min-w-0 overflow-hidden'}>
      <CodeMirror
        value={value}
        height={height}
        extensions={extensions}
        indentWithTab
        onChange={onChange}
        onCreateEditor={view => {
          viewRef.current = view;
          scrollToHighlight(view, highlightLine);
        }}
        placeholder={placeholder}
        readOnly={readOnly}
        basicSetup={{
          lineNumbers: true,
          highlightActiveLineGutter: true,
          highlightSpecialChars: true,
          foldGutter: true,
          drawSelection: true,
          dropCursor: true,
          allowMultipleSelections: true,
          indentOnInput: true,
          syntaxHighlighting: true,
          bracketMatching: true,
          closeBrackets: true,
          autocompletion: true,
          rectangularSelection: true,
          crosshairCursor: true,
          highlightActiveLine: true,
          highlightSelectionMatches: true,
          closeBracketsKeymap: true,
          searchKeymap: true,
          foldKeymap: true,
          completionKeymap: true,
          lintKeymap: true,
        }}
        theme="light"
        style={{
          fontSize: appearance === 'chat' ? '12px' : '14px',
          fontFamily: '"Space Mono", Monaco, Menlo, "Ubuntu Mono", Consolas, monospace',
        }}
      />
    </div>
  );
}
