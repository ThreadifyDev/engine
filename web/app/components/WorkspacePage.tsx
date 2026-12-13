import type { ReactNode } from 'react';
import AppLayout from './AppLayout';

type Props = {
  eyebrow: string;
  title: string;
  description: string;
  actions?: ReactNode;
  children: ReactNode;
  wide?: boolean;
  fullWidthTitle?: boolean;
};

export default function WorkspacePage({ eyebrow, title, description, actions, children, wide = false, fullWidthTitle = false }: Props) {
  return (
    <AppLayout>
      <div className="min-h-screen bg-cream px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className={wide ? 'mx-auto max-w-7xl' : 'mx-auto max-w-6xl'}>
          <header className="mb-9">
            <div className={fullWidthTitle
              ? 'flex flex-wrap items-center justify-between gap-x-4 gap-y-3 [container-type:inline-size]'
              : 'flex flex-wrap items-start justify-between gap-5'}>
              {fullWidthTitle ? <p className="eyebrow">{eyebrow}</p> : (
                <div className="min-w-0 sm:flex-1">
                  <p className="eyebrow mb-4">{eyebrow}</p>
                  <h1 className="break-words text-4xl leading-[1.05] text-ink sm:text-5xl">{title}</h1>
                </div>
              )}
              {actions && <div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">{actions}</div>}
              {fullWidthTitle && (
                <h1 className="w-full min-w-0 break-words text-[clamp(1.625rem,4.8cqi,2.5rem)] leading-[1.15] text-ink">{title}</h1>
              )}
            </div>
            <p className="mt-3 text-base font-semibold leading-7 text-stone-700">{description}</p>
          </header>
          {children}
        </div>
      </div>
    </AppLayout>
  );
}
