import { useNavigate, useLocation } from 'react-router';
import ThreadifyLogo from '~/components/ThreadifyLogo';
import { useState } from 'react';
import {
  ChevronLeft,
  ChevronRight,
  LogOut,
  LayoutDashboard,
  GitBranch,
  BookOpen,
  Plug,
  Settings,
  UserCircle
} from 'lucide-react';
import { api } from '~/lib/api';

interface SideNavProps {
  isCollapsed?: boolean;
  onToggle?: () => void;
  isMobileOpen?: boolean;
  onCloseMobile?: () => void;
}

export default function SideNav({ isCollapsed: controlledCollapsed, onToggle, isMobileOpen = false, onCloseMobile }: SideNavProps = {}) {
  const navigate = useNavigate();
  const location = useLocation();
  const [internalCollapsed, setInternalCollapsed] = useState(true);

  // Use controlled state if provided, otherwise use internal state
  const isCollapsed = controlledCollapsed !== undefined ? controlledCollapsed : internalCollapsed;
  const compact = isCollapsed && !isMobileOpen;
  const handleToggle = onToggle || (() => setInternalCollapsed(!internalCollapsed));

  const handleLogout = async () => {
    await api.logout();
  };

  const isActive = (path: string) => {
    // Exact match or starts with the path (for nested routes)
    return location.pathname === path || location.pathname.startsWith(path + '/');
  };

  // The four primary areas, then pages that sit outside them.
  const navItems = [
    { path: '/u/threads', label: 'Threads', icon: GitBranch },
    { path: '/u/rulebooks', label: 'Rulebooks', icon: BookOpen, also: ['/u/contracts'] },
    { path: '/u/connectors', label: 'Connectors', icon: Plug },
    { path: '/u/settings', label: 'Settings', icon: Settings },
  ];
  const moreItems = [
    { path: '/u/profiles', label: 'Entity Profiles', icon: UserCircle },
    { path: '/u/dashboard', label: 'Dashboard', icon: LayoutDashboard },
  ];

  return (
    <div
      className={`h-screen bg-cream border-r-[3px] border-ink flex-col fixed left-0 top-0 transition-all duration-300 z-[90] ${isMobileOpen ? 'w-64' : isCollapsed ? 'w-16' : 'w-64'} ${isMobileOpen ? 'translate-x-0 flex visible' : '-translate-x-full invisible lg:visible lg:translate-x-0 lg:flex'} `}
    >
      {/* Logo & Toggle */}
      <div className={`h-14 border-b-[3px] border-ink flex items-center ${compact ? 'justify-center' : 'justify-between px-4'}`}>
        {!compact && (
          <div
            className="cursor-pointer text-ink"
            onClick={() => navigate('/u/dashboard')}
          >
            <ThreadifyLogo height={24} />
          </div>
        )}
        <div className="flex gap-2">
          {/* Close button on mobile instead of expand/collapse */}
          {isMobileOpen ? (
            <button
              onClick={onCloseMobile}
              className="p-1.5 rounded-lg border-2 border-ink bg-white text-ink shadow-sm press lg:hidden"
              title="Close menu"
            >
              <ChevronLeft className="w-5 h-5" />
            </button>
          ) : null}
          <button
            onClick={handleToggle}
            className="p-1.5 rounded-lg border-2 border-ink bg-white text-ink shadow-sm press hidden lg:block"
            title={isCollapsed ? 'Expand sidebar' : 'Collapse sidebar'}
          >
            {isCollapsed ? <ChevronRight className="w-5 h-5" /> : <ChevronLeft className="w-5 h-5" />}
          </button>
        </div>
      </div>

      {/* Navigation Items */}
      <nav className={`flex-1 py-4 space-y-1 ${compact ? 'px-2' : 'px-3'}`} aria-label="Main">
        {[navItems, moreItems].map((group, groupIndex) => (
          <div key={groupIndex} className={`space-y-1 ${groupIndex ? 'mt-3 border-t-2 border-dashed border-ink/25 pt-3' : ''}`}>
            {group.map((item) => {
              const active = isActive(item.path) || ('also' in item && (item.also as string[]).some(isActive));
              return (
                <button
                  key={item.path}
                  onClick={() => { navigate(item.path); onCloseMobile?.(); }}
                  aria-current={active ? 'page' : undefined}
                  className={`min-h-[44px] py-2 text-left text-[15px] font-extrabold rounded-xl border-[2.5px] transition-all flex items-center gap-3 focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${compact ? 'mx-auto w-11 justify-center px-0' : 'w-full px-3'} ${active
                      ? 'bg-sun border-ink text-ink shadow'
                      : 'border-transparent text-ink hover:bg-white hover:border-ink'
                    }`}
                  title={isCollapsed ? item.label : undefined}
                >
                  <item.icon className="w-5 h-5 flex-shrink-0" />
                  {(!isCollapsed || isMobileOpen) && <span className="truncate">{item.label}</span>}
                </button>
              );
            })}
          </div>
        ))}
      </nav>

      {/* Logout Button */}
      <div className="p-3 border-t-[3px] border-ink">
        <button
          onClick={handleLogout}
          className={`w-full min-h-[40px] py-2 text-sm bg-white text-ink border-[2.5px] border-ink shadow-sm press font-extrabold rounded-xl flex items-center gap-2 ${compact ? 'justify-center px-0' : 'justify-start px-4'
            }`}
          title={isCollapsed && !isMobileOpen ? 'Logout' : undefined}
        >
          <LogOut className="w-4 h-4 flex-shrink-0" />
          {(!isCollapsed || isMobileOpen) && <span>Logout</span>}
        </button>
      </div>
    </div>
  );
}
