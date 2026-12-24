import { useEffect, useMemo, useState } from 'react';
import { Outlet, useNavigate, useLocation, Link } from 'react-router-dom';
import { Layout, Menu, Button, theme as antdTheme, Dropdown, Tooltip } from 'antd';
import {
  DashboardOutlined,
  AppstoreOutlined,
  SettingOutlined,
  BulbOutlined,
  BulbFilled,
  ExclamationCircleOutlined,
  ClockCircleOutlined,
  InboxOutlined,
  LogoutOutlined,
  UserOutlined,
  ScheduleOutlined,
  ThunderboltOutlined,
  HistoryOutlined,
} from '@ant-design/icons';
import { useTheme } from '../hooks/useTheme';
import { useFrontendConfig } from '../hooks/useFrontendConfig';
import { useAuthStatus } from '../hooks/useAuthStatus';
import { apiClient } from '../api/client';
import { apiPath } from '../basePath';
import { BrandMark } from '../components/BrandMark';
import { APP_NAME } from '../theme/brand';
import { getRoleColors } from '../theme/status';
import { NO_DATA_TOOLTIP, NO_DATA_WORD, railStatusFromStatuses, type ServiceReadout } from '../utils/serviceStatus';
import type { MenuProps } from 'antd';

const { Header, Sider, Content } = Layout;

type MenuItem = Required<MenuProps>['items'][number];

/** Rail and collapsed rail width (232px, collapsed 64px). */
const RAIL_WIDTH = 232;
const RAIL_COLLAPSED_WIDTH = 64;

/**
 * The item order is a product decision: Dashboard, Jobs, CronJobs, Actions, Action Executions,
 * Configuration and at the bottom — the "Queues" group (the main queue — Queue Jobs, delayed, dead
 * letter). The queues are grouped into one block: they are three states of one message stream.
 * `Debug` (/debug) stays hidden: the route in App.tsx is live, but it is diagnostics for
 * troubleshooting, not a working section.
 */
const MENU_ITEMS: MenuItem[] = [
  { key: '/', icon: <DashboardOutlined />, label: 'Dashboard' },
  { key: '/jobs', icon: <AppstoreOutlined />, label: 'Jobs' },
  { key: '/cronjobs', icon: <ScheduleOutlined />, label: 'CronJobs' },
  { key: '/actions', icon: <ThunderboltOutlined />, label: 'Actions' },
  { key: '/action-executions', icon: <HistoryOutlined />, label: 'Action Executions' },
  { type: 'divider' },
  { key: '/config', icon: <SettingOutlined />, label: 'Configuration' },
  {
    type: 'group',
    label: 'Queues',
    children: [
      { key: '/queue', icon: <InboxOutlined />, label: 'Queue Jobs' },
      { key: '/delayed', icon: <ClockCircleOutlined />, label: 'Delayed Messages' },
      { key: '/dlq', icon: <ExclamationCircleOutlined />, label: 'Dead Letter Queue' },
    ],
  },
];

/** Section names for breadcrumbs: the first path segment → the menu name. */
const SECTION_TITLES: Record<string, string> = {
  '': 'Dashboard',
  jobs: 'Jobs',
  delayed: 'Delayed Messages',
  dlq: 'Dead Letter Queue',
  cronjobs: 'CronJobs',
  actions: 'Actions',
  'action-executions': 'Action Executions',
  config: 'Configuration',
  queue: 'Queue Jobs',
  debug: 'Debug',
  login: 'Login',
};

/** Rail footer readout: two system tool indicators — redis and k8s. */

/** How often the rail footer readout is refreshed (a light request, not on every page). */
const RAIL_STATUS_INTERVAL_MS = 60_000;

export function MainLayout() {
  const navigate = useNavigate();
  const location = useLocation();
  const { mode, toggleTheme } = useTheme();
  const { token } = antdTheme.useToken();
  const frontendConfig = useFrontendConfig();
  // The "web-auth is configured" flag: without it the Logout item is an empty button (see userMenuItems).
  const authStatus = useAuthStatus();
  const [collapsed, setCollapsed] = useState(false);
  const [railStatus, setRailStatus] = useState<ReturnType<typeof railStatusFromStatuses> | null>(null);

  // The rail readout: redis (the `redis` section in /statuses — not a health component, see 5.8/5.9)
  // and k8s (the `k8s_controller` health component). An auxiliary indicator — stays silent on error.
  useEffect(() => {
    let cancelled = false;

    const loadRailStatus = () => {
      apiClient
        .getStatuses()
        .then((data) => {
          if (cancelled) return;

          setRailStatus(railStatusFromStatuses(data));
        })
        .catch(() => {
          if (!cancelled) setRailStatus(null);
        });
    };

    loadRailStatus();
    const timer = setInterval(loadRailStatus, RAIL_STATUS_INTERVAL_MS);

    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, []);

  // Keep the parent menu item highlighted on detail/sub-routes, e.g.
  // /jobs/:name, /jobs/create, /actions/:name -> /jobs, /actions.
  const selectedMenuKey = `/${location.pathname.split('/')[1] || ''}`;

  /**
   * Breadcrumbs: section + value (e.g. `Jobs / image-scan-2f9c41`). The product name is not
   * duplicated here: it lives only in the rail, `<title>` and the login screen.
   * The section is clickable: that is the way back to the list from a detail screen, and it works when arriving
   * by direct link too (unlike browser history).
   *
   * On a section root (a single path segment) there are no breadcrumbs: the only element duplicated the page
   * title (H1) and linked to itself — on hover it lit up as a link although there was no navigation.
   * On such screens the section shows the page title and the rail item highlight.
   */
  const crumbs = useMemo(() => {
    const segments = location.pathname.split('/').filter(Boolean);

    if (segments.length < 2) {
      return [];
    }

    const section = segments[0];

    // The value (job id, action name…) — as is: it is an identifier and we do not rename it.
    return [
      { title: SECTION_TITLES[section] ?? section, to: `/${section}` },
      { title: segments[1] },
    ];
  }, [location.pathname]);

  const handleMenuClick = ({ key }: { key: string }) => {
    navigate(key);
  };

  /**
   * Sign-out: the server drops the session and says whether the browser must go to the external logout
   * (`logoutURL` — IdP or proxy). Otherwise we return to the console login page.
   * The navigation is a full reload (not `navigate`) — to reset the SPA state
   * and not keep the previous session's data in memory.
   */
  const handleLogout = async () => {
    const { logoutURL } = await apiClient.logout();

    window.location.assign(logoutURL ?? apiPath('/login'));
  };

  /**
   * The user menu: the theme is always there, `Logout` only when web-auth is configured.
   * Without credentials and an external provider (`enabled=false` in `/api/v1/auth/status`) the server
   * has nothing to clear: `/api/v1/auth/logout` clears a missing cookie, and `/login` immediately
   * returns to `/` — the button would look functional but do nothing.
   */
  const userMenuItems: MenuProps['items'] = [
    {
      key: 'theme',
      icon: mode === 'dark' ? <BulbFilled /> : <BulbOutlined />,
      label: mode === 'dark' ? 'Light Mode' : 'Dark Mode',
      onClick: toggleTheme,
    },
  ];

  if (authStatus?.enabled === true) {
    userMenuItems.push({
      key: 'logout',
      icon: <LogoutOutlined />,
      label: 'Logout',
      onClick: () => {
        void handleLogout();
      },
    });
  }

  return (
    /*
     * The shell height is fixed to the window: the rail is always exactly 100vh, and only the
     * content scrolls: the rail footer is visible without scrolling.
     * With `minHeight: 100vh` a long list (e.g. 100 AE records) grew the document,
     * `Sider` stretched with it and the menu scrolled away with the page.
     */
    <Layout style={{ height: '100vh', overflow: 'hidden' }}>
      <Sider
        collapsible
        collapsed={collapsed}
        onCollapse={setCollapsed}
        breakpoint="lg"
        width={RAIL_WIDTH}
        collapsedWidth={RAIL_COLLAPSED_WIDTH}
        // theme="light" (not the default dark) — so the collapse trigger colours come
        // from tokens (lightTriggerBg), not from hardcoded #001529/#002140.
        theme="light"
        style={{
          background: token.colorBgContainer,
          borderRight: `1px solid ${token.colorBorderSecondary}`,
        }}
      >
        <div style={{ height: '100%', display: 'flex', flexDirection: 'column' }}>
          {/* Brand: mark + product name + version (the name lives only in the rail, <title> and the login screen) */}
          <div
            style={{
              minHeight: 64,
              display: 'flex',
              alignItems: 'center',
              justifyContent: collapsed ? 'center' : 'flex-start',
              gap: 10,
              padding: collapsed ? '12px 0' : '12px 16px',
              borderBottom: `1px solid ${token.colorBorderSecondary}`,
            }}
          >
            <BrandMark size={22} />
            {!collapsed && (
              <Tooltip
                title={
                  frontendConfig?.commit || frontendConfig?.buildTime ? (
                    <div style={{ display: 'flex', flexDirection: 'column' }}>
                      {frontendConfig.commit && <span>commit: {frontendConfig.commit}</span>}
                      {frontendConfig.buildTime && <span>build: {frontendConfig.buildTime}</span>}
                    </div>
                  ) : undefined
                }
              >
                <div style={{ minWidth: 0 }}>
                  <div style={{ fontSize: 14, fontWeight: 500, color: token.colorText }}>{APP_NAME}</div>
                  {frontendConfig?.version && (
                    <div style={{ fontSize: 11, color: token.colorTextTertiary }}>
                      {frontendConfig.version}
                    </div>
                  )}
                </div>
              </Tooltip>
            )}
          </div>

          {/* The menu area scrolls separately: in a short window all items stay reachable,
              while the readout footer stays at the bottom edge of the rail. */}
          <div style={{ flex: '1 1 auto', minHeight: 0, overflowY: 'auto' }}>
            <Menu
              mode="inline"
              selectedKeys={[selectedMenuKey]}
              items={MENU_ITEMS}
              onClick={handleMenuClick}
              style={{ borderRight: 0, background: 'transparent' }}
            />
          </div>

          {/* The rail footer stays at the bottom edge: the system tool readout */}
          <div
            style={{
              marginTop: 'auto',
              padding: collapsed ? '12px 0' : '12px 16px',
              borderTop: `1px solid ${token.colorBorderSecondary}`,
              display: 'grid',
              gap: 7,
              justifyItems: collapsed ? 'center' : 'start',
            }}
          >
            <RailIndicator label="redis" readout={railStatus?.redis} collapsed={collapsed} />
            <RailIndicator label="k8s" readout={railStatus?.k8s} collapsed={collapsed} />
          </div>
        </div>
      </Sider>
      <Layout>
        <Header
          style={{
            padding: '10px 22px',
            minHeight: 64,
            height: 'auto',
            background: token.colorBgContainer,
            borderBottom: `1px solid ${token.colorBorderSecondary}`,
            display: 'flex',
            alignItems: 'center',
            gap: 18,
            // Narrow width: breadcrumbs and the user button do not squeeze into a column; the button
            // wraps to a second line.
            flexWrap: 'wrap',
          }}
        >
          {/* Breadcrumbs: the section is clickable (back to the list, including via direct link), the value is the current screen.
              On a section root there are no breadcrumbs (see `crumbs`) — the title there would duplicate the page H1. */}
          {crumbs.length > 0 && (
            <nav aria-label="Breadcrumbs" style={{ fontSize: 11.5, color: token.colorTextTertiary }}>
              {crumbs.map((crumb, index) => (
                <span key={`${crumb.title}-${index}`}>
                  {index > 0 && <span style={{ padding: '0 6px' }}>/</span>}
                  {crumb.to ? (
                    <Link to={crumb.to} style={{ color: token.colorTextTertiary }}>
                      {crumb.title}
                    </Link>
                  ) : (
                    // The current screen is not a link: a hover highlight would promise navigation that is not there.
                    <span aria-current="page" style={{ color: token.colorText, fontWeight: 500 }}>
                      {crumb.title}
                    </span>
                  )}
                </span>
              ))}
            </nav>
          )}

          {/* The user button is pinned to the right edge of the header: the auto-refresh interval ticker
              is gone from here (the Refresh group on the page itself shows the interval). */}
          <div style={{ marginLeft: 'auto' }}>
            <Dropdown menu={{ items: userMenuItems }} trigger={['click']}>
              <Button type="text" icon={<UserOutlined />} size="large" aria-label="User menu" />
            </Dropdown>
          </div>
        </Header>
        {/* A flat container: canvas background + padding, no "card" around the page */}
        <Content
          style={{
            background: token.colorBgLayout,
            padding: '24px 22px 96px',
            minHeight: 280,
            overflow: 'auto',
          }}
        >
          <Outlet />
        </Content>
      </Layout>
    </Layout>
  );
}

/** The rail footer indicator: state dot + label (in the collapsed rail — only the dot with a tooltip). */
function RailIndicator({
  label,
  readout,
  collapsed,
}: {
  label: string;
  readout?: ServiceReadout;
  collapsed: boolean;
}) {
  const { token } = antdTheme.useToken();
  // Colours follow the status roles: the dot and the label share one colour, `idle` is quieter.
  const colors = getRoleColors(token);
  const { dot, text: textColor } = colors[readout?.role ?? 'idle'];
  const word = readout?.word ?? NO_DATA_WORD;
  // "No data" is not a status but the absence of a reply: the tooltip explains the difference,
  // while the colour stays neutral (role `idle`) — no false alarm.
  const tooltip = readout
    ? `${label}: ${readout.tooltip ?? readout.word}`
    : `${label}: ${word} — ${NO_DATA_TOOLTIP}`;

  return (
    <div style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 11.5 }}>
      {/* The dot sits at the left edge of the rail: the tooltip opens to the right, into the canvas.
          With the default `top` it was centred over the dot, and with a long reason
          (redis: <reason>) it went past the left edge of the screen. */}
      <Tooltip title={tooltip} placement="right">
        <span className="app-dot" style={{ background: dot }} />
      </Tooltip>
      {!collapsed && (
        <span style={{ color: textColor }}>
          <b style={{ fontWeight: 400, color: token.colorTextSecondary }}>{label}</b> {word}
        </span>
      )}
    </div>
  );
}
