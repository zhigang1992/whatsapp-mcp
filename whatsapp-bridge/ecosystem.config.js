// pm2 config for the bridge: pm2 start ecosystem.config.js && pm2 save
// The telert webhook id comes from TELERT_WEBHOOK_ID or the gitignored file
// .telert-webhook-id next to this file; it is not stored here.
module.exports = {
  apps: [
    {
      name: "whatsapp-bridge",
      script: "./whatsapp-bridge",
      cwd: __dirname,
      interpreter: "none",
      autorestart: true,
      restart_delay: 10000,
      // Exit codes for failures a restart cannot fix (client outdated,
      // logged out, temp ban, stream replaced). pm2 stops instead of looping.
      stop_exit_codes: [2, 3, 4, 5],
    },
  ],
};
