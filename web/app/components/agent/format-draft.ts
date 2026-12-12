/** Loaded on demand; formatting parses source without evaluating draft code. */
export async function formatDraft(source: string): Promise<string> {
  const [{ format }, typescript, estree] = await Promise.all([
    import('prettier/standalone'), import('prettier/plugins/typescript'), import('prettier/plugins/estree'),
  ]);
  return format(source, { parser: 'typescript', plugins: [typescript, estree], tabWidth: 2, printWidth: 72, singleQuote: false, trailingComma: 'all' });
}
