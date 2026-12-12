import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';

export default function AgentMarkdown({ text }: { text: string }) {
  return <div className="min-w-0 break-words text-[13px] leading-[1.75] text-stone-600 [&_p]:mb-3 [&_pre]:overflow-auto [&_pre]:rounded-lg [&_pre]:bg-stone-100 [&_pre]:p-3 [&_pre]:text-[11px] [&_ul]:list-disc [&_ul]:pl-5 [&_ol]:list-decimal [&_ol]:pl-5 [&_a]:underline [&_th]:border-b-2 [&_th]:border-stone-300 [&_th]:p-2 [&_th]:text-left [&_td]:border-b [&_td]:border-stone-200 [&_td]:p-2">
    <ReactMarkdown remarkPlugins={[remarkGfm]} components={{ table: ({ children }) => <div className="my-3 max-w-full overflow-x-auto"><table className="w-full text-xs">{children}</table></div> }}>{text}</ReactMarkdown>
  </div>;
}
