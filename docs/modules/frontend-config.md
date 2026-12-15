# Frontend build and tooling

| File or area | Role |
| --- | --- |
| `ui/index.html` and `src/main.tsx` | Vite HTML shell and React root |
| `src/index.css` | Tailwind v4 utilities and theme variables with light and dark variants |
| `vite.config.ts` | React and Tailwind plugins, `@` alias, and `/api` proxy to `127.0.0.1:8080`. Preserves the browser host and enables WebSocket upgrades |
| `tsconfig*.json` | TypeScript app and build tooling projects, bundler resolution, JSX and strict checks |
| `eslint.config.js` | ESLint flat config for TypeScript, React Hooks and React Refresh |
| `package.json` and `package-lock.json` | Scripts and dependency inputs. `npm ci` uses the lockfile. Build runs TypeScript then Vite |
| `Dockerfile` and `nginx.conf` | Node 22 builder and standalone Nginx SPA server with API and WebSocket proxy to `orchestrator:8080` |
| `.gitignore` and `.dockerignore` | Align local/build ignore rules and keep host dependency trees out of images |

The frontend requires Node 22.18 or later on the 22 line. Vite's usual development port is 5173 and production output is `ui/dist`. See [Build and deployment](../build-and-deploy.md) and [Dependencies](../dependencies.md).
