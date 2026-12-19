package com.limelight.p2plink;

import android.content.Context;
import android.text.TextUtils;

import com.limelight.LimeLog;
import com.limelight.computers.ComputerManagerService;
import com.limelight.nvstream.http.ComputerDetails;
import com.limelight.nvstream.http.NvHTTP;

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
 * inside Moonlight Android and auto-registers bound loopback IPs (127.0.0.1, 127.0.0.2, ...) into PcView.
 */
public final class P2PLinkManager {
    private static final String UI_ADDR = "127.0.0.1:19877";
    private static final P2PLinkManager INSTANCE = new P2PLinkManager();

    private final ExecutorService executor = Executors.newSingleThreadExecutor();
    private final Set<String> syncedIPs = Collections.synchronizedSet(new HashSet<>());
    private volatile TunnelController controller;
    private volatile boolean started;

    private P2PLinkManager() {}

    public static P2PLinkManager getInstance() {
        return INSTANCE;
    }

    public String getUiUrl() {
        return "http://" + UI_ADDR;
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
     * Automatically adds every bound P2P host loopback IP (127.0.0.1 = 3700X, 127.0.0.2 = Mac mini M4, ...)
     * into Moonlight's ComputerManagerService so host cards appear natively without manual IP entry.
     */
    public void syncBoundHosts(final ComputerManagerService.ComputerManagerBinder binder) {
        if (binder == null) {
            return;
        }
        executor.execute(() -> {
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
        });
    }

    public void resetSyncCache() {
        syncedIPs.clear();
    }
}
