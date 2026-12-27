/// <reference types="vite/client" />
import { render } from 'preact';
import './styles/ui.css';
import './styles/screens.css';
import { App } from './ui/App';
import { httpEngine } from './http-engine';
import { reportErrors } from './debug';

reportErrors();

render(<App engine={httpEngine()} />, document.getElementById('root')!);
