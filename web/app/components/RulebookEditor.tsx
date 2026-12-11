import CodeMirror from '@uiw/react-codemirror';
import { EditorView } from '@codemirror/view';

interface RulebookEditorProps {
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  height?: string;
  readOnly?: boolean;
  appearance?: 'default' | 'soft';
  ariaLabel?: string;
}

export default function RulebookEditor({
  value,
  onChange,
  placeholder = 'import { rulebook, buildRule } from "@threadify/rules";',
  height = '400px',
  readOnly = false,
  appearance = 'default',
  ariaLabel = 'Rulebook source',
}: RulebookEditorProps) {
  return (
    <div className={appearance === 'soft' ? 'overflow-hidden' : 'border-2 border-black'}>
      <CodeMirror
        value={value}
        height={height}
        extensions={[
          EditorView.lineWrapping,
          EditorView.contentAttributes.of({ 'aria-label': ariaLabel }),
          ...(appearance === 'soft' ? [EditorView.theme({
            '&': { backgroundColor: '#fff' },
            '&.cm-focused': { outline: 'none' },
            '.cm-scroller': { fontFamily: '"Space Mono", ui-monospace, SFMono-Regular, Menlo, monospace', lineHeight: '1.8' },
            '.cm-content': { padding: '20px 0' },
            '.cm-line': { padding: '0 16px' },
            '.cm-gutters': { backgroundColor: '#FFFBF3', color: '#827E96', border: 'none', padding: '0 4px 0 8px' },
            '.cm-activeLine, .cm-activeLineGutter': { backgroundColor: '#FFF6E5' },
          })] : []),
        ]}
        onChange={onChange}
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
          fontSize: '14px',
          fontFamily: '"Space Mono", Monaco, Menlo, "Ubuntu Mono", Consolas, monospace',
        }}
      />
    </div>
  );
}
