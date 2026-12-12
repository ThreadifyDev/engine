import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';

export default function ProcessMarkdown({ children }: { children: string }) {
  return <div className="min-w-0 break-words text-sm leading-7 text-stone-700 [&_h1]:mb-4 [&_h1]:mt-6 [&_h1]:font-sans [&_h1]:text-xl [&_h1]:font-bold [&_h2]:mb-3 [&_h2]:mt-6 [&_h2]:font-sans [&_h2]:text-lg [&_h2]:font-bold [&_h3]:mb-2 [&_h3]:mt-5 [&_h3]:font-sans [&_h3]:text-base [&_h3]:font-semibold [&_h4]:mb-2 [&_h4]:mt-4 [&_h4]:font-sans [&_h4]:font-semibold [&_h5]:font-sans [&_h6]:font-sans [&_p]:mb-3 [&_strong]:font-bold [&_strong]:text-stone-900 [&_ul]:mb-4 [&_ul]:list-disc [&_ul]:pl-6 [&_ol]:mb-4 [&_ol]:list-decimal [&_ol]:pl-6 [&_li]:my-1 [&_li>p]:mb-1 [&_blockquote]:my-4 [&_blockquote]:border-l-2 [&_blockquote]:border-stone-300 [&_blockquote]:pl-4 [&_blockquote]:text-stone-500 [&_a]:text-indigo-700 [&_a]:underline [&_a]:underline-offset-2 [&_code]:rounded [&_code]:bg-stone-100 [&_code]:px-1 [&_code]:py-0.5 [&_code]:font-mono [&_code]:text-xs [&_pre]:my-4 [&_pre]:overflow-x-auto [&_pre]:rounded-lg [&_pre]:bg-stone-100 [&_pre]:p-4 [&_pre]:leading-6 [&_pre_code]:bg-transparent [&_pre_code]:p-0 [&_hr]:my-5 [&_hr]:border-stone-200 [&_th]:border-b [&_th]:border-stone-300 [&_th]:bg-stone-50 [&_th]:px-3 [&_th]:py-2 [&_th]:text-left [&_th]:font-semibold [&_td]:border-b [&_td]:border-stone-200 [&_td]:px-3 [&_td]:py-2 [&>:first-child]:mt-0 [&>:last-child]:mb-0">
    <ReactMarkdown skipHtml remarkPlugins={[remarkGfm]} components={{
      img: () => null,
      table: ({ children }) => <div className="my-4 max-w-full overflow-x-auto rounded-lg border border-stone-200"><table className="w-full text-sm leading-6 [overflow-wrap:anywhere] [&_td]:align-top [&_th]:align-top [&_tr>:first-child]:min-w-36">{children}</table></div>,
    }}>{children}</ReactMarkdown>
  </div>;
}
