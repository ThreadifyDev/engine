import { useNavigate, useLocation } from 'react-router';
import ThreadifyLogo from '~/components/ThreadifyLogo';
import { useEffect, useRef, useState } from 'react';
import {
  ChevronLeft,
  ChevronRight,
  ChevronUp,
  LogOut,
  LayoutDashboard,
  GitBranch,
  BookOpen,
  Briefcase,
  Plug,
  Settings,
  Fingerprint,
  FileText,
  ExternalLink
} from 'lucide-react';
import { api } from '~/lib/api';
import { useSession } from '~/components/SessionProvider';
import { DOCS_URL } from '~/components/GettingStartedGuide';
import { useAgent } from '~/components/agent/agent-context';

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
  const { isEnabled: agentEnabled } = useAgent();
  const [internalCollapsed, setInternalCollapsed] = useState(true);
  const [footerOpen, setFooterOpen] = useState(false);
  const footerRef = useRef<HTMLDivElement>(null);

  // Use controlled state if provided, otherwise use internal state
  const isCollapsed = controlledCollapsed !== undefined ? controlledCollapsed : internalCollapsed;
  const compact = isCollapsed && !isMobileOpen;
  const handleToggle = onToggle || (() => setInternalCollapsed(!internalCollapsed));

  // Close the bottom options popover when clicking outside or pressing Escape.
  useEffect(() => {
    if (!footerOpen) return;
    const handlePointerDown = (event: MouseEvent) => {
      if (footerRef.current && !footerRef.current.contains(event.target as Node)) {
        setFooterOpen(false);
      }
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setFooterOpen(false);
      }
    };
    document.addEventListener('mousedown', handlePointerDown);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handlePointerDown);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [footerOpen]);

  // Collapse the bottom popover when navigating to another page.
  useEffect(() => {
    setFooterOpen(false);
  }, [location.pathname]);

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

  // Main navigation areas with Dashboard first, followed by secondary workspace views.
  const navItems = [
    { path: '/u/dashboard', label: 'Dashboard', icon: LayoutDashboard, allowed: true },
    { path: '/u/threads', label: 'Threads', icon: GitBranch, allowed: can('query.execution.read') },
    { path: '/u/rulebooks', label: 'Rulebooks', icon: BookOpen, allowed: can('rulebook.read.*') },
    { path: '/u/jobs', label: 'Jobs', icon: Briefcase, allowed: can('rulebook.read.*') },
    { path: '/u/connectors', label: 'Connectors', icon: Plug, allowed: true },
  ].filter(item => item.allowed);
  const moreItems = [
    { path: '/u/processes', label: 'Process designer', icon: FileText, allowed: agentEnabled && can('agent.use') },
    { path: '/u/profiles', label: 'Entity Profiles', icon: Fingerprint, allowed: can('entity_profile_type.read') },
  ].filter(item => item.allowed);
  const navGroups = [navItems, moreItems].filter(group => group.length > 0);
  const footerActive = onSettings || onAccount;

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
        {navGroups.map((group, groupIndex) => (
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

      {/* Consolidated upward-expanding footer menu for Documentation, Settings, Profile, and Logout */}
      <div ref={footerRef} className="relative p-3 border-t-[3px] border-ink">
        <div
          id="sidenav-footer-menu"
          hidden={!footerOpen}
          className={`absolute bottom-full mb-2 z-[100] rounded-2xl border-[3px] border-ink bg-cream p-2 shadow-lg space-y-1.5 ${
            compact ? 'left-2 w-60' : 'left-3 right-3'
          }`}
        >
          <a
            href={DOCS_URL}
            target="_blank"
            rel="noreferrer"
            onClick={() => { setFooterOpen(false); onCloseMobile?.(); }}
            aria-label="Documentation"
            className="min-h-[40px] w-full rounded-xl border-[2.5px] border-transparent px-3 py-2 text-left text-ink flex items-center gap-3 transition-all hover:bg-white hover:border-ink focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark"
          >
            <FileText className="h-4 w-4 shrink-0" />
            <span className="truncate text-sm font-extrabold text-ink">Documentation</span>
            <ExternalLink className="ml-auto h-3.5 w-3.5 shrink-0 text-stone-500" aria-hidden="true" />
          </a>
          {settingsAllowed && (
            <button
              type="button"
              onClick={() => { setFooterOpen(false); navigate('/u/settings'); onCloseMobile?.(); }}
              aria-current={onSettings ? 'page' : undefined}
              className={`min-h-[40px] w-full rounded-xl border-[2.5px] px-3 py-2 text-left flex items-center gap-3 transition-all focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${onSettings ? 'bg-sun border-ink shadow' : 'border-transparent hover:bg-white hover:border-ink'}`}
            >
              <Settings className="h-4 w-4 shrink-0" />
              <span className="truncate text-sm font-extrabold text-ink">Settings</span>
            </button>
          )}
          {!isServiceAccount && (
            <button
              type="button"
              onClick={() => { setFooterOpen(false); navigate('/u/account'); onCloseMobile?.(); }}
              aria-current={onAccount ? 'page' : undefined}
              className={`min-h-[40px] w-full rounded-xl border-[2.5px] px-2.5 py-1.5 text-left flex items-center gap-3 transition-all focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${onAccount ? 'bg-sun border-ink shadow' : 'border-transparent hover:bg-white hover:border-ink'}`}
            >
              <span aria-hidden="true" className="flex h-7 w-7 shrink-0 items-center justify-center rounded-full border-2 border-ink bg-cloud-light font-display text-xs text-ink">{initials || '?'}</span>
              <span className="min-w-0">
                <span className="block truncate text-sm font-extrabold text-ink">{displayName}</span>
                <span className="block truncate text-[11px] font-bold text-stone-500">Your profile</span>
              </span>
            </button>
          )}
          <div className="border-t-2 border-dashed border-ink/25 pt-1.5">
            <button
              type="button"
              onClick={() => { setFooterOpen(false); void handleLogout(); }}
              className="w-full min-h-[38px] px-3 py-1.5 text-sm bg-white text-ink border-[2.5px] border-ink shadow-sm press font-extrabold rounded-xl flex items-center gap-2.5"
            >
              <LogOut className="w-4 h-4 flex-shrink-0" />
              <span>Logout</span>
            </button>
          </div>
        </div>

        <button
          type="button"
          onClick={() => setFooterOpen(prev => !prev)}
          aria-expanded={footerOpen}
          aria-controls="sidenav-footer-menu"
          aria-label={compact ? 'More options' : undefined}
          title={compact ? 'More options' : undefined}
          className={`min-h-[44px] rounded-xl border-[2.5px] text-left flex items-center gap-2.5 transition-all focus-visible:outline focus-visible:outline-[3px] focus-visible:outline-offset-2 focus-visible:outline-cloud-dark ${
            compact ? 'mx-auto w-11 justify-center px-0' : 'w-full px-2.5 py-1.5'
          } ${
            footerOpen || footerActive
              ? 'bg-sun border-ink text-ink shadow'
              : 'bg-white border-ink text-ink shadow-sm hover:bg-sun-light press'
          }`}
        >
          {!compact && !isServiceAccount && (
            <span aria-hidden="true" className="flex h-7 w-7 shrink-0 items-center justify-center rounded-full border-2 border-ink bg-cloud-light font-display text-xs text-ink">
              {initials || '?'}
            </span>
          )}
          {!compact && (
            <span className="min-w-0 flex-1 truncate text-sm font-extrabold text-ink">
              {isServiceAccount ? 'Workspace menu' : displayName}
            </span>
          )}
          <ChevronUp
            className={`h-5 w-5 shrink-0 transition-transform duration-150 ${footerOpen ? 'rotate-180' : ''}`}
            aria-hidden="true"
          />
        </button>
      </div>
    </div>
  );
}
