import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router';
import App from './root';
// Fonts are bundled so a self-hosted Engine needs no outside requests.
import '@fontsource-variable/nunito';
import '@fontsource/lilita-one';
import '@fontsource/space-mono/400.css';
import '@fontsource/space-mono/700.css';
import './styles/tailwind.css';

createRoot(document.getElementById('root')!).render(<BrowserRouter><App /></BrowserRouter>);
