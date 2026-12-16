import CopyButton from '~/components/CopyButton';
import { useState } from 'react';
import { ChevronDown, ChevronRight } from 'lucide-react';
import { type SubStep } from '~/lib/graphql';
import { formatDistanceToNow } from 'date-fns';
import RightSidebar from '~/components/RightSidebar';

function formatPayload(payload: any): string {
  if (!payload) return '';
  if (typeof payload === 'string') {
    try {
      const parsed = JSON.parse(payload);
      return JSON.stringify(parsed, null, 2);
    } catch {
      return payload;
    }
  }
  try {
    return JSON.stringify(payload, null, 2);
  } catch {
    return String(payload);
  }
}

function Payload({ text }: { text: string }) {
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between text-xs font-medium text-gray-600">
        Payload
        <CopyButton text={text} label="Copy payload" compact />
      </div>
      <pre className="max-h-60 overflow-x-auto rounded border-2 border-ink bg-white p-2 font-mono text-xs">{text}</pre>
    </div>
  );
}

interface SubStateSidebarProps {
  subSteps: SubStep[];
  stepName: string;
  stepStartedAt?: string;
  onClose: () => void;
  onBack: () => void;
}

export function SubStateSidebar({ subSteps, stepName, stepStartedAt, onClose, onBack }: SubStateSidebarProps) {
  // Calculate time relative to step start
  const getRelativeTime = (recordedAt: string): string => {
    if (!stepStartedAt) return formatDistanceToNow(new Date(recordedAt), { addSuffix: true });
    
    const stepStart = new Date(stepStartedAt).getTime();
    const subStepRecorded = new Date(recordedAt).getTime();
    const diffMs = subStepRecorded - stepStart;
    
    if (diffMs < 0) return '0ms after step start';
    if (diffMs < 1000) return `${diffMs}ms after step start`;
    if (diffMs < 60000) return `${(diffMs / 1000).toFixed(2)}s after step start`;
    if (diffMs < 3600000) return `${(diffMs / 60000).toFixed(2)}m after step start`;
    return `${(diffMs / 3600000).toFixed(2)}h after step start`;
  };
  
  // Truncate step name if too long
  const truncatedStepName = stepName.length > 20 ? stepName.substring(0, 20) + '...' : stepName;
  const [expandedIndex, setExpandedIndex] = useState<number>(0);
  return (
    <RightSidebar
      isOpen={true}
      onClose={onClose}
      title={
        <div className="flex items-center gap-2">
          <button
            onClick={onBack}
            className="flex items-center gap-1 text-sm text-gray-600 hover:text-gray-900 transition-colors"
          >
            <ChevronRight className="w-4 h-4 rotate-180" />
            Back
          </button>
          <span className="text-gray-300">|</span>
          <span>Sub State ({truncatedStepName})</span>
        </div>
      }
      width="lg"
    >
      <div>
          {subSteps.length === 0 ? (
            <div className="text-sm text-gray-500">No substates found</div>
          ) : (
            <div className="space-y-2">
              {subSteps.map((subStep, index) => (
                <div key={subStep.id} className="border-2 border-ink rounded-lg overflow-hidden">
                  {/* Accordion Header */}
                  <button
                    onClick={() => setExpandedIndex(expandedIndex === index ? -1 : index)}
                    className="w-full p-3 text-left hover:bg-gray-50 transition-colors"
                  >
                    <div className="flex items-center justify-between">
                      <div className="flex items-center gap-2 flex-1 min-w-0">
                        {expandedIndex === index ? (
                          <ChevronDown className="w-4 h-4 text-gray-400 flex-shrink-0" />
                        ) : (
                          <ChevronRight className="w-4 h-4 text-gray-400 flex-shrink-0" />
                        )}
                        <div className="flex-1 min-w-0">
                          <div className="font-medium text-sm text-gray-900 truncate">
                            {subStep.name}
                          </div>
                          <div className="text-xs text-gray-500 mt-0.5">
                            {getRelativeTime(subStep.recordedAt)}
                          </div>
                        </div>
                      </div>
                      <span className={`ml-2 px-2 py-0.5 text-xs font-medium rounded-full flex-shrink-0 ${
                        subStep.status === 'success' ? 'bg-green-200 text-ink ring-2 ring-inset ring-ink' :
                        subStep.status === 'failed' ? 'bg-red-200 text-ink ring-2 ring-inset ring-ink' :
                        subStep.status === 'in_progress' ? 'bg-blue-200 text-ink ring-2 ring-inset ring-ink' :
                        'bg-gray-100 text-gray-800'
                      }`}>
                        {subStep.status}
                      </span>
                    </div>
                  </button>

                  {/* Accordion Content */}
                  {expandedIndex === index && (
                    <div className="border-t border-gray-200 p-3 bg-gray-50 space-y-3">
                      {/* Payload */}
                      {subStep.payload && (typeof subStep.payload === 'string' ? subStep.payload.length > 0 : Object.keys(subStep.payload).length > 0) && (
                        <Payload text={formatPayload(subStep.payload)} />
                      )}

                    </div>
                  )}
                </div>
              ))}
            </div>
          )}
      </div>
    </RightSidebar>
  );
}
