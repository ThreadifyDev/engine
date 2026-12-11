import type { ReactNode } from 'react';
import AppLayout from './AppLayout';

type Props = {
  eyebrow: string;
  title: string;
  description: string;
  actions?: ReactNode;
  children: ReactNode;
  wide?: boolean;
};

export default function WorkspacePage({ eyebrow, title, description, actions, children, wide = false }: Props) {
  return (
    <AppLayout>
      <div className="min-h-screen bg-cream px-4 py-7 sm:px-7 sm:py-10 lg:px-10">
        <div className={wide ? 'mx-auto max-w-7xl' : 'mx-auto max-w-6xl'}>
          <header className="mb-9">
            <div className="flex flex-wrap items-start justify-between gap-5">
              <div className="min-w-0 sm:flex-1">
                <p className="eyebrow mb-4">{eyebrow}</p>
                <h1 className="break-words text-4xl leading-[1.05] text-ink sm:text-5xl">{title}</h1>
              </div>
              {actions && <div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">{actions}</div>}
            </div>
            <p className="mt-3 text-base font-semibold leading-7 text-stone-700">{description}</p>
          </header>
          {children}
        </div>
      </div>
    </AppLayout>
  );
}
