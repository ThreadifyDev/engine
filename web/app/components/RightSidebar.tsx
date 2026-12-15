import { X } from 'lucide-react';
import { useLayoutEffect, useRef, type ReactNode } from 'react';

interface RightSidebarProps {
  isOpen: boolean;
  onClose: () => void;
  title: string | ReactNode;
  children: ReactNode;
  width?: 'sm' | 'md' | 'lg';
  scrollKey?: string;
}

export default function RightSidebar({ 
  isOpen, 
  onClose, 
  title, 
  children,
  scrollKey,
  width = 'md'
}: RightSidebarProps) {
  const widthClasses = {
    sm: 'w-full sm:w-80',
    md: 'w-full sm:w-96',
    lg: 'w-full sm:w-[32rem]'
  };

  const panel = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (panel.current && scrollKey) panel.current.scrollTop = 0;
  }, [scrollKey]);
  if (!isOpen) return null;

  return (
    <>
      {/* Backdrop */}
      <div 
        className="fixed inset-0 bg-ink/20 z-[81] lg:z-40"
        onClick={onClose}
      />
      
      {/* Sidebar */}
      <div 
        ref={panel}
        className={`fixed right-0 top-0 h-full ${widthClasses[width]} bg-white border-l-[3px] border-ink shadow-xl overflow-y-auto z-[85] lg:z-50 animate-slide-in-right`}
      >
        {/* Header */}
        <div className="sticky top-0 bg-cream border-b-[3px] border-ink p-4 flex items-center justify-between gap-3 z-10">
          <h3 className="min-w-0 font-display text-lg text-ink sm:text-xl">{title}</h3>
          <button
            onClick={onClose}
            aria-label="Close panel"
            className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border-[2.5px] border-ink bg-white shadow-sm press"
          >
            <X className="w-5 h-5 text-ink" strokeWidth={3} />
          </button>
        </div>

        {/* Content */}
        <div className="p-4 sm:p-6">
          {children}
        </div>
      </div>
    </>
  );
}
