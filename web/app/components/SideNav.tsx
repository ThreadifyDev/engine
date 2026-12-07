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
  Fingerprint,
  FileText,
  ExternalLink
} from 'lucide-react';
import { api } from '~/lib/api';
import { useSession } from '~/components/SessionProvider';
import { DOCS_URL } from '~/components/GettingStartedGuide';

interface SideNavProps {
  isCollapsed?: boolean;
  onToggle?: () => void;
  isMobileOpen?: boolean;
  onCloseMobile?: () => void;
}

const isActiveAccount = (pathname: string) => pathname === '/u/account';

export default function SideNav({ isCollapsed: controlledCollapsed, onToggle, isMobileOpen = false, onCloseMobile }: SideNavProps = {}) {
  const navigate = useNavigate();
  const location = useLocation();
  const [internalCollapsed, setInternalCollapsed] = useState(true);

  // Use controlled state if provided, otherwise use internal state
  const isCollapsed = controlledCollapsed !== undefined ? controlledCollapsed : internalCollapsed;
  const compact = isCollapsed && !isMobileOpen;
  const handleToggle = onToggle || (() => setInternalCollapsed(!internalCollapsed));

  // Your own profile, opened from your avatar at the bottom of the sidebar.
  const { user: sessionUser, isServiceAccount, can, canAny } = useSession();
  const user = sessionUser ?? api.getStoredUser();
  const displayName = user?.full_name || user?.email || 'Your profile';
  const initials = (user?.full_name || user?.email || '?').split(/[\s@._-]+/).filter(Boolean).slice(0, 2).map(part => part[0]!.toUpperCase()).join('');
  const onAccount = isActiveAccount(location.pathname);

  const handleLogout = async () => {
    await api.logout();
  };

  const isActive = (path: string) => {
    // Exact match or starts with the path (for nested routes)
    return location.pathname === path || location.pathname.startsWith(path + '/');
  };
  // Plan & AI credits is a Settings tab, so Settings stays highlighted there too.
  const onSettings = isActive('/u/settings');
  const settingsAllowed = !isServiceAccount || canAny([
    'engine_settings.read',
    'ai_settings.read',
    'member.view',
    'team.create',
    'team.update',
    'team.delete',
    'apikey.read',
    'serviceaccount.read',
    'company.update',
  ]);

  // Main navigation areas, then pages that sit outside them.
  const navItems = [
    { path: '/u/threads', label: 'Threads', icon: GitBranch, allowed: can('query.execution.read') },
    { path: '/u/rulebooks', label: 'Rulebooks', icon: BookOpen, also: ['/u/contracts'], allowed: can('contract.read.*') },
    { path: '/u/connectors', label: 'Connectors', icon: Plug, allowed: canAny(['ingestion_rules.read', 'action_mappings.read', 'fused_connector.read']) },
  ].filter(item => item.allowed);
  const moreItems = [
    { path: '/u/profiles', label: 'Entity Profiles', icon: Fingerprint, allowed: can('entity_profile_type.read') },
    { path: '/u/dashboard', label: 'Dashboard', icon: LayoutDashboard, allowed: true },
  ].filter(item => item.allowed);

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
      <nav className={`min-h-0 flex-1 overflow-y-auto py-4 space-y-1 ${compact ? 'px-2' : 'px-3'}`} aria-label="Main">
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

      {/* Documentation, Settings and your profile, then Logout */}
      <div className="p-3 border-t-[3px] border-ink space-y-2">
        <a
          href={DOCS_URL}
          target="_blank"
          rel="noreferrer"
          onClick={() => onCloseMobile?.()}
          title={compact ? 'Documentation' : undefined}
          aria-label={compact ? 'Documentation' : undefined}
          className={`min-h-[44px] rounded-xl border-[2.5px] border-transparent text-left text-ink flex items-center gap-3 transition-all hover:bg-white hover:border-ink focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${compact ? 'mx-auto w-11 justify-center px-0 py-1' : 'w-full px-3 py-2'}`}
        >
          <FileText className="h-5 w-5 shrink-0" />
          {!compact && (
            <>
              <span className="truncate text-sm font-extrabold text-ink">Documentation</span>
              <ExternalLink className="ml-auto h-3.5 w-3.5 shrink-0 text-stone-500" aria-hidden="true" />
            </>
          )}
        </a>
        {settingsAllowed && (
          <button
            onClick={() => { navigate('/u/settings'); onCloseMobile?.(); }}
            aria-current={onSettings ? 'page' : undefined}
            title={compact ? 'Settings' : undefined}
            aria-label={compact ? 'Settings' : undefined}
            className={`min-h-[44px] rounded-xl border-[2.5px] text-left flex items-center gap-3 transition-all focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${compact ? 'mx-auto w-11 justify-center px-0 py-1' : 'w-full px-3 py-2'} ${onSettings ? 'bg-sun border-ink shadow' : 'border-transparent hover:bg-white hover:border-ink'}`}
          >
            <Settings className="h-5 w-5 shrink-0" />
            {!compact && <span className="truncate text-sm font-extrabold text-ink">Settings</span>}
          </button>
        )}
        {!isServiceAccount && (
          <button
            onClick={() => { navigate('/u/account'); onCloseMobile?.(); }}
            aria-current={onAccount ? 'page' : undefined}
            aria-label={compact ? `Your profile: ${displayName}` : undefined}
            title={compact ? 'Your profile' : undefined}
            className={`min-h-[44px] rounded-xl border-[2.5px] text-left flex items-center gap-3 transition-all focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${compact ? 'mx-auto w-11 justify-center px-0 py-1' : 'w-full px-2 py-1.5'} ${onAccount ? 'bg-sun border-ink shadow' : 'border-transparent hover:bg-white hover:border-ink'}`}
          >
            <span aria-hidden="true" className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full border-[2.5px] border-ink bg-cloud-light font-display text-sm text-ink">{initials || '?'}</span>
            {!compact && <span className="min-w-0">
              <span className="block truncate text-sm font-extrabold text-ink">{displayName}</span>
              <span className="block truncate text-[11px] font-bold text-stone-500">Your profile</span>
            </span>}
          </button>
        )}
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
