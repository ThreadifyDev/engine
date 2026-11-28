import { Toast } from '../hooks/useToast';
import { X, CheckCircle, XCircle, AlertTriangle, Info } from 'lucide-react';

interface ToastContainerProps {
  toasts: Toast[];
  onRemove: (id: string) => void;
}

export default function ToastContainer({ toasts, onRemove }: ToastContainerProps) {
  if (toasts.length === 0) return null;

  const getIcon = (type: Toast['type']) => {
    switch (type) {
      case 'success':
        return <CheckCircle className="w-5 h-5 text-green-800" strokeWidth={2.5} />;
      case 'error':
        return <XCircle className="w-5 h-5 text-red-700" strokeWidth={2.5} />;
      case 'warning':
        return <AlertTriangle className="w-5 h-5 text-yellow-800" strokeWidth={2.5} />;
      case 'info':
        return <Info className="w-5 h-5 text-blue-800" strokeWidth={2.5} />;
    }
  };

  const getStyles = (type: Toast['type']) => {
    switch (type) {
      case 'success':
        return 'bg-mint';
      case 'error':
        return 'bg-[#FFE3E3]';
      case 'warning':
        return 'bg-sun-light';
      case 'info':
        return 'bg-cloud-light';
    }
  };

  return (
    <div className="fixed top-4 right-4 z-50 space-y-2">
      {toasts.map((toast) => (
        <div
          key={toast.id}
          className={`flex items-center gap-3 px-4 py-3 rounded-2xl border-[3px] border-ink shadow-md min-w-[300px] max-w-md animate-slide-in-right motion-reduce:animate-none ${getStyles(toast.type)}`}
        >
          {getIcon(toast.type)}
          <p className="flex-1 text-sm font-bold text-ink">{toast.message}</p>
          <button
            onClick={() => onRemove(toast.id)}
            className="flex h-7 w-7 items-center justify-center rounded-lg border-2 border-ink bg-white text-ink press"
          >
            <X className="w-4 h-4" />
          </button>
        </div>
      ))}
    </div>
  );
}
