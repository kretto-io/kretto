import { Card, Spin, Tabs } from 'antd';
import { CodeBlock } from '../components/CodeBlock';
import { PageHeader } from '../components/PageHeader';
import { apiClient } from '../api/client';
import { useAsyncData } from '../hooks/useAsyncData';

/** Section separator in the GET /config response: the configuration first, then the Actions YAML. */
const SECTIONS_SEPARATOR = '\n---\n\n';

/**
 * Splits the single `GET /config` response into two sections: the service configuration and the
 * Actions YAML (`<action name>: {spec: ...}`). Without the separator (older backend) everything is
 * treated as configuration and the Actions section stays empty.
 */
function splitConfigDocument(raw: string): { configYaml: string; actionsYaml: string } {
  const index = raw.indexOf(SECTIONS_SEPARATOR);
  if (index === -1) {
    return { configYaml: raw.trim(), actionsYaml: '' };
  }

  return {
    configYaml: raw.slice(0, index).trim(),
    actionsYaml: raw.slice(index + SECTIONS_SEPARATOR.length).trim(),
  };
}

export function ConfigView() {
  // Cancelling the request when leaving the page lives in useAsyncData.
  const configQuery = useAsyncData((signal) => apiClient.getConfig(signal), []);
  const config = configQuery.data ?? null;
  const loading = configQuery.loading;

  if (loading) {
    return (
      <div style={{ textAlign: 'center', padding: 100 }}>
        <Spin size="large" />
      </div>
    );
  }

  const failure = 'Failed to load configuration';
  const sections = config ? splitConfigDocument(config) : null;

  return (
    <div>
      <PageHeader title="Configuration" />
      <Tabs
        defaultActiveKey="actions"
        items={[
          {
            key: 'actions',
            label: 'Actions',
            children: (
              <Card>
                <CodeBlock
                  value={sections ? sections.actionsYaml || '-' : failure}
                  maxHeight={560}
                  caption="GET /api/v1/config — Actions section"
                />
              </Card>
            ),
          },
          {
            key: 'config',
            label: 'Configuration',
            children: (
              <Card>
                <CodeBlock
                  value={sections ? sections.configYaml || '-' : failure}
                  maxHeight={560}
                  caption="GET /api/v1/config — service configuration"
                />
              </Card>
            ),
          },
        ]}
      />
    </div>
  );
}