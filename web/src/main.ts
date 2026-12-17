import { mount } from 'svelte';
import './app.css';
import App from './App.svelte';

const theme = localStorage.getItem('rc.theme');
if (theme === 'light' || theme === 'dark') {
  document.documentElement.dataset.theme = theme;
} else if (window.matchMedia('(prefers-color-scheme: light)').matches) {
  document.documentElement.dataset.theme = 'light';
}

const app = mount(App, { target: document.getElementById('app')! });

export default app;
