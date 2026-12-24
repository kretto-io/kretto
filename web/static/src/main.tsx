import '@ant-design/v5-patch-for-react-19';
import './styles/global.css';
import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import App from './App';
import { FaroErrorBoundary } from './components/FaroErrorBoundary';
import { initFaro } from './instrumentation/faro';

initFaro();

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <FaroErrorBoundary>
      <App />
    </FaroErrorBoundary>
  </StrictMode>,
);
