/** Threadify's cartoon cast, drawn to match threadify.dev. Decorative: hidden from assistive tech. */

type MascotProps = { className?: string };

const INK = '#1B1B2F';
const SKIN = '#F2C29B';

/** The Threadify referee, whistle in mouth. */
export function Referee({ className = '' }: MascotProps) {
  return (
    <svg viewBox="0 0 140 180" className={className} aria-hidden="true" focusable="false">
      <path d="M98 80 L122 40" stroke={INK} strokeWidth="13" strokeLinecap="round" />
      <path d="M98 80 L122 40" stroke={SKIN} strokeWidth="7" strokeLinecap="round" />
      <rect x="50" y="128" width="14" height="40" rx="6" fill={INK} />
      <rect x="76" y="128" width="14" height="40" rx="6" fill={INK} />
      <ellipse cx="55" cy="170" rx="13" ry="7" fill={INK} />
      <ellipse cx="85" cy="170" rx="13" ry="7" fill={INK} />
      <rect x="38" y="72" width="64" height="62" rx="16" fill="#FFFFFF" />
      <rect x="50" y="74" width="8" height="58" fill={INK} />
      <rect x="66" y="74" width="8" height="58" fill={INK} />
      <rect x="82" y="74" width="8" height="58" fill={INK} />
      <rect x="38" y="72" width="64" height="62" rx="16" fill="none" stroke={INK} strokeWidth="4" />
      <path d="M42 86 L26 114" stroke={INK} strokeWidth="13" strokeLinecap="round" />
      <path d="M42 86 L26 114" stroke={SKIN} strokeWidth="7" strokeLinecap="round" />
      <circle cx="70" cy="44" r="28" fill={SKIN} stroke={INK} strokeWidth="4" />
      <path d="M42 40 Q44 14 70 14 Q96 14 98 40 Z" fill={INK} />
      <path d="M70 38 L112 38" stroke={INK} strokeWidth="6" strokeLinecap="round" />
      <path d="M54 45 L64 47 M86 45 L76 47" stroke={INK} strokeWidth="3" strokeLinecap="round" />
      <circle cx="60" cy="51" r="3.5" fill={INK} />
      <circle cx="80" cy="51" r="3.5" fill={INK} />
      <path d="M56 70 Q70 94 84 70" fill="none" stroke="#FF6B6B" strokeWidth="3" />
      <rect x="62" y="60" width="16" height="9" rx="3" fill="#FFC83D" stroke={INK} strokeWidth="3" />
    </svg>
  );
}

/** The friendly AI agent from the homepage pitch. */
export function AgentBot({ className = '' }: MascotProps) {
  return (
    <svg viewBox="0 0 100 120" className={className} aria-hidden="true" focusable="false">
      <line x1="50" y1="10" x2="50" y2="24" stroke={INK} strokeWidth="4" />
      <circle cx="50" cy="9" r="6" fill="#FFC83D" stroke={INK} strokeWidth="3" />
      <path d="M30 84 L14 98 M70 84 L86 98" stroke={INK} strokeWidth="6" strokeLinecap="round" />
      <rect x="16" y="24" width="68" height="48" rx="16" fill="#7DB7FF" stroke={INK} strokeWidth="4" />
      <circle cx="37" cy="47" r="8" fill="#FFFFFF" stroke={INK} strokeWidth="3" />
      <circle cx="63" cy="47" r="8" fill="#FFFFFF" stroke={INK} strokeWidth="3" />
      <circle cx="39" cy="48" r="3.5" fill={INK} />
      <circle cx="65" cy="48" r="3.5" fill={INK} />
      <path d="M40 61 Q50 67 60 61" fill="none" stroke={INK} strokeWidth="3" strokeLinecap="round" />
      <rect x="28" y="76" width="44" height="34" rx="10" fill="#7DB7FF" stroke={INK} strokeWidth="4" />
      <rect x="42" y="84" width="16" height="10" rx="3" fill="#FFF6E5" stroke={INK} strokeWidth="3" />
    </svg>
  );
}

/** A card the referee holds up: yellow to warn, red to stop. */
export function RefCard({ className = '', color = 'yellow' }: MascotProps & { color?: 'yellow' | 'red' }) {
  return (
    <svg viewBox="0 0 40 52" className={className} aria-hidden="true" focusable="false">
      <rect x="4" y="4" width="32" height="44" rx="5" fill={color === 'red' ? '#FF6B6B' : '#FFC83D'} stroke={INK} strokeWidth="4" transform="rotate(-8 20 26)" />
    </svg>
  );
}
