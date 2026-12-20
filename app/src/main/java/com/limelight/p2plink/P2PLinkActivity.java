package com.limelight.p2plink;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.content.Intent;
import android.graphics.Color;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.view.Window;
import android.webkit.JavascriptInterface;
import android.webkit.JsResult;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;

import com.limelight.R;
import com.limelight.utils.RemotePlayScanner;

import org.json.JSONObject;

/**
 * Native-fused P2P Multi-Host & 3-Route Management Activity embedded inside Moonlight Android.
 * Matches Axixi Moonlight's cosmic-violet glass design language (#050711 / #141329 / #7C3AED),
 * provides native camera QR scanning for new hosts, and syncs newly assigned 127.0.0.X loopback
 * addresses directly back into PcView.
 */
public class P2PLinkActivity extends Activity {
    private WebView webView;

    @SuppressLint("SetJavaScriptEnabled")
    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);

        P2PLinkManager.getInstance().ensureStarted(this);

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.LOLLIPOP) {
            Window window = getWindow();
            window.setStatusBarColor(Color.parseColor("#0B081D"));
            window.setNavigationBarColor(Color.parseColor("#050711"));
        }

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setBackgroundResource(R.drawable.bg_home_root);
        root.setFitsSystemWindows(true);

        // Native-fused cosmic violet top bar matching view_home_top_bar
        LinearLayout bar = new LinearLayout(this);
        bar.setOrientation(LinearLayout.HORIZONTAL);
        bar.setGravity(Gravity.CENTER_VERTICAL);
        bar.setPadding(dp(16), dp(10), dp(16), dp(8));

        int btnSize = dp(40);

        ImageButton backBtn = new ImageButton(this);
        backBtn.setBackgroundResource(R.drawable.bg_home_circle_button);
        backBtn.setImageResource(R.drawable.ic_home_back);
        backBtn.setScaleType(ImageView.ScaleType.CENTER_INSIDE);
        backBtn.setPadding(dp(9), dp(9), dp(9), dp(9));
        backBtn.setContentDescription("返回");
        backBtn.setOnClickListener(v -> {
            P2PLinkManager.getInstance().resetSyncCache();
            finish();
        });
        bar.addView(backBtn, new LinearLayout.LayoutParams(btnSize, btnSize));

        TextView title = new TextView(this);
        title.setText("P2P·月光 节点");
        title.setTextColor(Color.parseColor("#F7F5FF"));
        title.setTextSize(TypedValue.COMPLEX_UNIT_SP, 18);
        title.getPaint().setFakeBoldText(true);
        LinearLayout.LayoutParams titleLp = new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        titleLp.setMarginStart(dp(12));
        bar.addView(title, titleLp);

        ImageButton scanBtn = new ImageButton(this);
        scanBtn.setBackgroundResource(R.drawable.bg_home_circle_button);
        scanBtn.setImageResource(R.drawable.ic_home_qr_scan);
        scanBtn.setScaleType(ImageView.ScaleType.CENTER_INSIDE);
        scanBtn.setPadding(dp(9), dp(9), dp(9), dp(9));
        scanBtn.setContentDescription("扫码添加新设备");
        scanBtn.setOnClickListener(v -> openNativeQRScanner());
        LinearLayout.LayoutParams scanLp = new LinearLayout.LayoutParams(btnSize, btnSize);
        scanLp.setMarginEnd(dp(10));
        bar.addView(scanBtn, scanLp);

        TextView doneBtn = new TextView(this);
        doneBtn.setText("同步返回");
        doneBtn.setTextColor(Color.WHITE);
        doneBtn.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        doneBtn.getPaint().setFakeBoldText(true);
        doneBtn.setGravity(Gravity.CENTER);
        doneBtn.setBackgroundResource(R.drawable.bg_p2p_primary_pill);
        doneBtn.setClickable(true);
        doneBtn.setFocusable(true);
        doneBtn.setOnClickListener(v -> {
            P2PLinkManager.getInstance().resetSyncCache();
            finish();
        });
        bar.addView(doneBtn, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, dp(36)));

        root.addView(bar, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));

        // Embedded cosmic-violet transparent WebView for local multi-host UI
        webView = new WebView(this);
        webView.setBackgroundColor(Color.TRANSPARENT);
        webView.setOverScrollMode(View.OVER_SCROLL_NEVER);
        WebSettings ws = webView.getSettings();
        ws.setJavaScriptEnabled(true);
        ws.setDomStorageEnabled(true);
        ws.setDatabaseEnabled(true);
        ws.setCacheMode(WebSettings.LOAD_NO_CACHE);
        webView.addJavascriptInterface(new AndroidBridge(), "P2PLinkAndroid");

        webView.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                Uri uri = request.getUrl();
                if (uri != null && !"127.0.0.1".equals(uri.getHost())) {
                    try {
                        startActivity(new Intent(Intent.ACTION_VIEW, uri));
                    } catch (Exception ignored) {
                    }
                    return true;
                }
                return false;
            }
        });
        webView.setWebChromeClient(new WebChromeClient() {
            @Override
            public boolean onJsAlert(WebView view, String url, String message, JsResult result) {
                Toast.makeText(P2PLinkActivity.this, message, Toast.LENGTH_SHORT).show();
                result.confirm();
                return true;
            }
        });

        root.addView(webView, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        setContentView(root);

        // Give Go engine a tiny head start on very first cold launch
        final boolean openAdd = getIntent() != null && getIntent().getBooleanExtra("open_add", false);
        webView.postDelayed(() -> {
            if (!isFinishing() && webView != null) {
                String url = P2PLinkManager.getInstance().getUiUrl();
                if (openAdd) {
                    url += "&add=1";
                }
                webView.loadUrl(url);
            }
        }, 300);
    }

    private void openNativeQRScanner() {
        RemotePlayScanner scanner = new RemotePlayScanner();
        scanner.setP2PLinkResult(decoded -> runOnUiThread(() -> {
            if (webView != null) {
                String js = "window.onNativeQRScanned && window.onNativeQRScanned("
                        + JSONObject.quote(decoded) + ");";
                webView.evaluateJavascript(js, null);
            }
        }));
        scanner.show(getFragmentManager(), "p2p_qr_scanner");
    }

    private final class AndroidBridge {
        @JavascriptInterface
        public void scanQR() {
            runOnUiThread(P2PLinkActivity.this::openNativeQRScanner);
        }

        @JavascriptInterface
        public void onHostChanged() {
            P2PLinkManager.getInstance().resetSyncCache();
        }
    }

    @Override
    public void onBackPressed() {
        P2PLinkManager.getInstance().resetSyncCache();
        super.onBackPressed();
    }

    @Override
    protected void onDestroy() {
        if (webView != null) {
            webView.destroy();
            webView = null;
        }
        super.onDestroy();
    }

    private int dp(int v) {
        return (int) TypedValue.applyDimension(
                TypedValue.COMPLEX_UNIT_DIP, v, getResources().getDisplayMetrics());
    }
}
