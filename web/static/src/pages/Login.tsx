import { useState, useEffect } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { Card, Divider, Form, Input, Button, Typography, Space, Spin, theme as antdTheme } from 'antd';
import { LockOutlined, UserOutlined } from '@ant-design/icons';
import { apiClient, ApiError } from '../api/client';
import { apiPath } from '../basePath';
import { errorToastText } from '../utils/errors';
import { showErrorToast, showSuccessToast } from '../utils/toast';
import { BrandMark } from '../components/BrandMark';
import { APP_NAME } from '../theme/brand';
import type { AuthProvider } from '../types';

const { Title, Text } = Typography;

/**
 * The toast text for a failed sign-in. The server distinguishes refusals by code: 401 — wrong credentials,
 * 429 — brute-force protection kicked in (plus Retry-After). Before, any non-2xx was shown
 * as "Invalid credentials", and the limit was indistinguishable from a password typo.
 */
function loginErrorMessage(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 401) {
      return 'Invalid credentials';
    }

    if (err.status === 429) {
      const wait = err.retryAfterSec;

      return wait !== undefined && wait > 0
        ? `Too many login attempts, try again in ~${wait}s`
        : 'Too many login attempts, try again later';
    }
  }

  return errorToastText('Login failed', err);
}

/**
 * Sign-in provider refusals arrive as a redirect to `<basePath>login?auth_error=<code>`.
 * The codes are a closed backend contract (the list of sign-in methods comes from the API); the UI does not parse
 * the server text: an unknown code degrades to a generic message.
 */
const AUTH_ERROR_TEXTS: Record<string, string> = {
  state_mismatch: 'Sign-in session is no longer valid, please try again',
  state_expired: 'Sign-in session expired, please try again',
  idp_unavailable: 'Identity provider is unavailable, try again later',
  idp_error: 'Identity provider returned an error',
  id_token_invalid: 'Identity provider response could not be verified',
  group_denied: 'Your account is not allowed to use this console',
  role_denied: 'Your account has no role in this console',
};

function authErrorText(code: string): string {
  return AUTH_ERROR_TEXTS[code] ?? 'Sign-in failed, please try again';
}

/**
 * Where to return the browser after sign-in (`rd`). The current path is taken from the browser as is: it already
 * includes the deployment base path, and the server accepts only paths inside it.
 * On the login page itself we return the console root, otherwise we would end up here again after sign-in.
 */
function redirectTarget(): string {
  const current = `${window.location.pathname}${window.location.search}`;

  return current.startsWith(apiPath('/login')) ? apiPath('/') : current;
}

export function Login() {
  const navigate = useNavigate();
  const location = useLocation();
  const [loading, setLoading] = useState(false);
  const [checking, setChecking] = useState(true);
  const [providers, setProviders] = useState<AuthProvider[]>([]);
  const [passwordEnabled, setPasswordEnabled] = useState(true);
  const { token } = antdTheme.useToken();

  // A provider refusal arrived as a redirect: <basePath>login?auth_error=<code>. The toast is shown
  // once and the parameter is removed from the address — otherwise it would repeat on a page reload.
  const authError = new URLSearchParams(location.search).get('auth_error');

  useEffect(() => {
    if (!authError) {
      return;
    }

    showErrorToast(authErrorText(authError));
    window.history.replaceState(window.history.state, '', window.location.pathname);
  }, [authError]);

  // Sign-in methods: an empty list (including 404 in the OSS build) — password only
  useEffect(() => {
    let cancelled = false;

    apiClient.getAuthProviders().then((response) => {
      if (cancelled) {
        return;
      }

      setProviders(response.providers);
      setPasswordEnabled(response.passwordEnabled);
    });

    return () => {
      cancelled = true;
    };
  }, []);

  // Determines whether auth is needed and whether a session already exists
  useEffect(() => {
    let cancelled = false;

    async function check() {
      try {
        const status = await apiClient.getAuthStatus();
        if (!cancelled) {
          if (!status.enabled || status.authenticated) {
            navigate('/', { replace: true });
            return;
          }
          setChecking(false);
        }
      } catch {
        // A network error — stay on the login form
        if (!cancelled) {
          setChecking(false);
        }
      }
    }

    check();

    return () => {
      cancelled = true;
    };
  }, [navigate]);

  /**
   * Provider sign-in: the browser goes to its loginURL (already with the base path — the server adds
   * the prefix), `rd` returns the user to the screen they started from.
   */
  const handleProviderLogin = (provider: AuthProvider) => {
    window.location.assign(`${provider.loginURL}?rd=${encodeURIComponent(redirectTarget())}`);
  };

  const handleBasicLogin = async (values: { username: string; password: string }) => {
    setLoading(true);
    try {
      await apiClient.login(values.username, values.password);
      showSuccessToast('Logged in successfully');
      navigate('/', { replace: true });
    } catch (err) {
      showErrorToast(loginErrorMessage(err));
    } finally {
      setLoading(false);
    }
  };

  if (checking) {
    return (
      <div
        style={{
          minHeight: '100vh',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          background: token.colorBgLayout,
        }}
      >
        <Space direction="vertical" align="center" size="middle">
          <Spin size="large" />
          <Typography.Text type="secondary">Checking authentication...</Typography.Text>
        </Space>
      </div>
    );
  }

  return (
    <div
      style={{
        minHeight: '100vh',
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'center',
        background: token.colorBgLayout,
      }}
    >
      <Card
        style={{ width: 420, boxShadow: token.boxShadow }}
        styles={{ body: { padding: 32 } }}
      >
        <div style={{ textAlign: 'center', marginBottom: 32 }}>
          <BrandMark size={48} />
          <Title level={2} style={{ marginTop: 16, marginBottom: 4 }}>
            {APP_NAME}
          </Title>
          <Text type="secondary">Authentication required</Text>
        </div>

        {providers.length > 0 && (
          <Space direction="vertical" size="small" style={{ width: '100%' }}>
            {providers.map((provider) => (
              <Button key={provider.id} size="large" block onClick={() => handleProviderLogin(provider)}>
                Sign in with {provider.name}
              </Button>
            ))}
          </Space>
        )}

        {providers.length > 0 && passwordEnabled && <Divider plain>or</Divider>}

        {passwordEnabled && (
          <Form onFinish={handleBasicLogin} layout="vertical" size="large">
            <Form.Item
              name="username"
              rules={[{ required: true, message: 'Username is required' }]}
            >
              <Input prefix={<UserOutlined />} placeholder="Username" />
            </Form.Item>
            <Form.Item
              name="password"
              rules={[{ required: true, message: 'Password is required' }]}
            >
              <Input.Password prefix={<LockOutlined />} placeholder="Password" />
            </Form.Item>
            <Form.Item>
              <Button type="primary" htmlType="submit" loading={loading} block>
                Sign In
              </Button>
            </Form.Item>
          </Form>
        )}

        {!passwordEnabled && providers.length === 0 && (
          <Text type="secondary">No sign-in methods are configured. Contact your administrator.</Text>
        )}
      </Card>
    </div>
  );
}