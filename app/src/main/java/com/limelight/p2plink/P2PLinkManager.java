package com.limelight.p2plink;

import android.content.Context;
import android.os.Handler;
import android.os.Looper;
import android.text.TextUtils;

import com.limelight.LimeLog;
import com.limelight.computers.ComputerManagerService;
import com.limelight.nvstream.http.ComputerDetails;
import com.limelight.nvstream.http.NvHTTP;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.File;
import java.util.Collections;
import java.util.HashSet;
import java.util.Set;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

import mobile.Mobile;
import mobile.TunnelController;

/**
 * Manages the in-process Go Multi-Host P2P TunnelController (Tailcat Self-Hosted / Public / Direct Relay)
 * inside Moonlight Android, handles direct QR pairing, and auto-registers bound loopback IPs
 * (127.0.0.1, 127.0.0.2, ...) into PcView.
 */
public final class P2PLinkManager {
    private static final String UI_ADDR = "127.0.0.1:19877";
    private static final P2PLinkManager INSTANCE = new P2PLinkManager();

    private final ExecutorService executor = Executors.newSingleThreadExecutor();
    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private final Set<String> syncedIPs = Collections.synchronizedSet(new HashSet<>());
    private volatile TunnelController controller;
    private volatile boolean started;

    public interface PairCallback {
        void onSuccess(String hostName, String bindIP);
        void onError(String message);
    }

    public interface SummaryCallback {
        void onSummary(String summaryText);
    }

    private P2PLinkManager() {}

    public static P2PLinkManager getInstance() {
        return INSTANCE;
    }

    public String getUiUrl() {
        return "http://" + UI_ADDR + "/?embed=android";
    }

    public void ensureStarted(Context context) {
        if (started) {
            return;
        }
        final Context appCtx = context.getApplicationContext();
        executor.execute(() -> {
            if (started) {
                return;
            }
            try {
                File dir = new File(appCtx.getFilesDir(), "p2plink");
                if (!dir.exists()) {
                    dir.mkdirs();
                }
                TunnelController tc = Mobile.newTunnelController();
                tc.startMultiHost(dir.getAbsolutePath(), UI_ADDR);
                controller = tc;
                started = true;
                LimeLog.info("P2PLinkManager started multi-host engine at " + UI_ADDR);
            } catch (Throwable t) {
                LimeLog.severe("P2PLinkManager failed to start: " + t.getMessage());
            }
        });
    }

    public String[] getBoundLoopbackIPs() {
        TunnelController tc = controller;
        if (tc == null) {
            return new String[0];
        }
        try {
            String csv = tc.boundLoopbackIPsCSV();
            if (TextUtils.isEmpty(csv)) {
                return new String[0];
            }
            return csv.split(",");
        } catch (Throwable t) {
            LimeLog.warning("P2PLinkManager getBoundLoopbackIPs failed: " + t.getMessage());
            return new String[0];
        }
    }

    /**
     * Pairs a brand-new host directly from a scanned QR code (p2plink://invite/... or 6-digit code),
     * automatically allocates a fresh 127.0.0.X loopback IP, and syncs it into Moonlight immediately.
     */
    public void pairByScannedQR(
            final Context context,
            final String qrContent,
            final ComputerManagerService.ComputerManagerBinder binder,
            final PairCallback callback) {
        ensureStarted(context);
        executor.execute(() -> {
            TunnelController tc = controller;
            if (tc == null) {
                if (callback != null) {
                    mainHandler.post(() -> callback.onError("P2P 引擎正在初始化，请稍后再试"));
                }
                return;
            }
            try {
                String json = tc.pairByInviteURI(qrContent);
                String hostName = "新主机";
                String bindIP = "";
                if (!TextUtils.isEmpty(json)) {
                    JSONObject obj = new JSONObject(json);
                    hostName = obj.optString("host_name", hostName);
                    bindIP = obj.optString("local_bind_ip", "");
                }
                resetSyncCache();
                if (binder != null) {
                    syncBoundHostsInternal(binder);
                }
                final String finalName = hostName;
                final String finalIP = bindIP;
                if (callback != null) {
                    mainHandler.post(() -> callback.onSuccess(finalName, finalIP));
                }
            } catch (Throwable t) {
                String msg = t.getMessage() != null ? t.getMessage() : "扫码配对失败";
                LimeLog.warning("P2PLinkManager pairByScannedQR failed: " + msg);
                if (callback != null) {
                    mainHandler.post(() -> callback.onError(msg));
                }
            }
        });
    }

    /**
     * Loads a concise live summary for the native home screen P2P card.
     */
    public void fetchStatusSummary(final SummaryCallback callback) {
        if (callback == null) {
            return;
        }
        executor.execute(() -> {
            TunnelController tc = controller;
            String text = "扫码接入新电脑 · 多主机自动分配地址";
            if (tc != null) {
                try {
                    String raw = tc.statusJSON();
                    if (!TextUtils.isEmpty(raw)) {
                        JSONObject root = new JSONObject(raw);
                        JSONArray hosts = root.optJSONArray("hosts");
                        int total = hosts != null ? hosts.length() : 0;
                        if (total > 0) {
                            int online = 0;
                            double bestLat = 0;
                            for (int i = 0; i < total; i++) {
                                JSONObject h = hosts.optJSONObject(i);
                                if (h == null) continue;
                                JSONObject snap = h.optJSONObject("snapshot");
                                if (snap != null && snap.optBoolean("connected", false)) {
                                    online++;
                                    double lat = snap.optDouble("latency_ms", 0);
                                    if (lat > 0 && (bestLat == 0 || lat < bestLat)) {
                                        bestLat = lat;
                                    }
                                }
                            }
                            if (online > 0 && bestLat > 0) {
                                text = "已接入 " + total + " 台主机 · 直连延迟 " + Math.round(bestLat) + "ms";
                            } else if (online > 0) {
                                text = "已接入 " + total + " 台主机 · " + online + " 台在线";
                            } else {
                                text = "已接入 " + total + " 台主机 · 点击管理与切线路";
                            }
                        }
                    }
                } catch (Throwable ignored) {
                }
            }
            final String out = text;
            mainHandler.post(() -> callback.onSummary(out));
        });
    }

    /**
     * Automatically adds every bound P2P host loopback IP (127.0.0.1 = 3700X, 127.0.0.2 = Mac mini M4, ...)
     * into Moonlight's ComputerManagerService so host cards appear natively without manual IP entry.
     */
    public void syncBoundHosts(final ComputerManagerService.ComputerManagerBinder binder) {
        if (binder == null) {
            return;
        }
        executor.execute(() -> syncBoundHostsInternal(binder));
    }

    private void syncBoundHostsInternal(final ComputerManagerService.ComputerManagerBinder binder) {
        String[] ips = getBoundLoopbackIPs();
        for (String rawIp : ips) {
            String ip = rawIp == null ? "" : rawIp.trim();
            if (ip.isEmpty() || syncedIPs.contains(ip)) {
                continue;
            }
            try {
                ComputerDetails details = new ComputerDetails();
                details.manualAddress = new ComputerDetails.AddressTuple(ip, NvHTTP.DEFAULT_HTTP_PORT);
                if (binder.addComputerBlocking(details)) {
                    syncedIPs.add(ip);
                    LimeLog.info("P2PLinkManager synced host at " + ip);
                }
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                return;
            } catch (Throwable t) {
                LimeLog.warning("P2PLinkManager sync failed for " + ip + ": " + t.getMessage());
            }
        }
    }

    public void resetSyncCache() {
        syncedIPs.clear();
    }
}
