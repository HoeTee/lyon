package com.lyonbot.app

import android.Manifest
import android.annotation.SuppressLint
import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Color
import android.net.Uri
import android.os.Bundle
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.webkit.CookieManager
import android.webkit.JavascriptInterface
import android.webkit.PermissionRequest
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView
import androidx.activity.OnBackPressedCallback
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AlertDialog
import androidx.appcompat.app.AppCompatActivity
import androidx.browser.customtabs.CustomTabColorSchemeParams
import androidx.browser.customtabs.CustomTabsIntent
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat

class MainActivity : AppCompatActivity() {

    private lateinit var webView: WebView
    private lateinit var errorOverlay: LinearLayout
    private lateinit var errorText: TextView
    private val backgroundColor by lazy { getColor(R.color.lyon_bg) }

    private var filePathCallback: ValueCallback<Array<Uri>>? = null
    private var pendingAudioPermissionRequest: PermissionRequest? = null

    private val audioPermissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted ->
        val req = pendingAudioPermissionRequest
        pendingAudioPermissionRequest = null
        if (req == null) return@registerForActivityResult
        if (granted) {
            req.grant(arrayOf(PermissionRequest.RESOURCE_AUDIO_CAPTURE))
        } else {
            req.deny()
        }
    }

    private val fileChooserLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) { result ->
        val cb = filePathCallback
        filePathCallback = null
        if (cb == null) return@registerForActivityResult
        val uris = WebChromeClient.FileChooserParams.parseResult(result.resultCode, result.data)
        cb.onReceiveValue(uris)
    }

    private val prefs by lazy {
        getSharedPreferences("lyonbot_prefs", Context.MODE_PRIVATE)
    }

    private fun currentServerUrl(): String {
        val saved = prefs.getString("server_url", null)?.trim()
        return if (!saved.isNullOrEmpty()) saved else BuildConfig.DEFAULT_SERVER_URL
    }

    private fun currentServerHost(): String? {
        return try {
            Uri.parse(currentServerUrl()).host?.lowercase()
        } catch (_: Exception) {
            null
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        WindowCompat.setDecorFitsSystemWindows(window, true)
        window.statusBarColor = backgroundColor
        window.navigationBarColor = backgroundColor
        WindowInsetsControllerCompat(window, window.decorView).apply {
            isAppearanceLightStatusBars = false
            isAppearanceLightNavigationBars = false
        }

        val root = FrameLayout(this).apply {
            setBackgroundColor(backgroundColor)
        }

        webView = WebView(this).apply {
            setBackgroundColor(backgroundColor)
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT
            )
        }

        errorOverlay = buildErrorOverlay()
        root.addView(webView)
        root.addView(errorOverlay)
        setContentView(root)

        ViewCompat.setOnApplyWindowInsetsListener(root) { v, insets ->
            val sys = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.ime())
            v.setPadding(sys.left, sys.top, sys.right, sys.bottom)
            insets
        }

        configureWebView()

        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                webView.evaluateJavascript(
                    """
                    window.__lyonBackConsumed = false;
                    window.dispatchEvent(new Event('lyon:back'));
                    window.__lyonBackConsumed === true;
                    """.trimIndent()
                ) { consumed ->
                    if (isFinishing || isDestroyed || consumed == "true") return@evaluateJavascript
                    if (webView.canGoBack()) webView.goBack() else finish()
                }
            }
        })

        webView.loadUrl(currentServerUrl())
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun configureWebView() {
        val cm = CookieManager.getInstance()
        cm.setAcceptCookie(true)
        cm.setAcceptThirdPartyCookies(webView, true)

        webView.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            databaseEnabled = true
            allowFileAccess = false
            allowContentAccess = true
            mediaPlaybackRequiresUserGesture = false
            cacheMode = WebSettings.LOAD_DEFAULT
            mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
            userAgentString = "$userAgentString LyonBotAndroid/${BuildConfig.VERSION_NAME}"
        }

        webView.addJavascriptInterface(AndroidJsBridge(), "LyonAndroid")

        webView.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(
                view: WebView?,
                request: WebResourceRequest?
            ): Boolean {
                val uri = request?.url ?: return false
                val scheme = uri.scheme?.lowercase() ?: ""
                if (scheme != "http" && scheme != "https") {
                    openInExternalBrowser(uri.toString())
                    return true
                }
                val host = uri.host?.lowercase() ?: ""
                val serverHost = currentServerHost()

                // Google & GitHub OAuth MUST open in Chrome Custom Tabs (never inside WebView).
                if (host.endsWith("google.com") ||
                    host.endsWith("googleapis.com") ||
                    host == "github.com" ||
                    (serverHost != null && host != serverHost)
                ) {
                    openInCustomTab(uri.toString())
                    return true
                }
                return false
            }

            override fun onPageFinished(view: WebView?, url: String?) {
                errorOverlay.visibility = View.GONE
                CookieManager.getInstance().flush()
            }

            override fun onReceivedError(
                view: WebView?,
                request: WebResourceRequest?,
                error: WebResourceError?
            ) {
                if (request?.isForMainFrame == true) {
                    errorText.text = "Unable to connect to ${currentServerUrl()}\n(${error?.description ?: "network error"})"
                    errorOverlay.visibility = View.VISIBLE
                }
            }
        }

        webView.webChromeClient = object : WebChromeClient() {
            override fun onPermissionRequest(request: PermissionRequest?) {
                if (request == null) return
                val wantsAudio = request.resources.contains(PermissionRequest.RESOURCE_AUDIO_CAPTURE)
                if (!wantsAudio) {
                    request.deny()
                    return
                }
                val granted = ContextCompat.checkSelfPermission(
                    this@MainActivity,
                    Manifest.permission.RECORD_AUDIO
                ) == PackageManager.PERMISSION_GRANTED
                if (granted) {
                    runOnUiThread {
                        request.grant(arrayOf(PermissionRequest.RESOURCE_AUDIO_CAPTURE))
                    }
                } else {
                    pendingAudioPermissionRequest?.deny()
                    pendingAudioPermissionRequest = request
                    audioPermissionLauncher.launch(Manifest.permission.RECORD_AUDIO)
                }
            }

            override fun onPermissionRequestCanceled(request: PermissionRequest?) {
                if (pendingAudioPermissionRequest === request) pendingAudioPermissionRequest = null
            }

            override fun onShowFileChooser(
                webView: WebView?,
                filePathCallback: ValueCallback<Array<Uri>>?,
                fileChooserParams: FileChooserParams?
            ): Boolean {
                this@MainActivity.filePathCallback?.onReceiveValue(null)
                this@MainActivity.filePathCallback = filePathCallback
                return try {
                    val intent = fileChooserParams?.createIntent()
                        ?: Intent(Intent.ACTION_GET_CONTENT).apply {
                            addCategory(Intent.CATEGORY_OPENABLE)
                            type = "*/*"
                        }
                    fileChooserLauncher.launch(intent)
                    true
                } catch (_: Exception) {
                    this@MainActivity.filePathCallback = null
                    false
                }
            }
        }
    }

    private fun buildErrorOverlay(): LinearLayout {
        val container = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            setBackgroundColor(backgroundColor)
            setPadding(64, 64, 64, 64)
            visibility = View.GONE
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT
            )
        }

        val title = TextView(this).apply {
            text = "LyonBot"
            textSize = 20f
            setTextColor(Color.parseColor("#F5F5F5"))
            gravity = Gravity.CENTER
        }

        errorText = TextView(this).apply {
            textSize = 13f
            setTextColor(Color.parseColor("#A3A3A3"))
            gravity = Gravity.CENTER
            setPadding(0, 20, 0, 36)
        }

        val retryBtn = Button(this).apply {
            text = "Retry"
            setOnClickListener {
                errorOverlay.visibility = View.GONE
                webView.loadUrl(currentServerUrl())
            }
        }

        val changeBtn = Button(this).apply {
            text = "Server URL"
            setOnClickListener { showServerUrlDialog() }
        }

        container.addView(title)
        container.addView(errorText)
        container.addView(retryBtn)
        container.addView(changeBtn)
        return container
    }

    private fun showServerUrlDialog() {
        val input = EditText(this).apply {
            setText(currentServerUrl())
            setSingleLine(true)
        }
        AlertDialog.Builder(this)
            .setTitle("Lyon Server URL")
            .setView(input)
            .setPositiveButton("Save") { _, _ ->
                val raw = input.text.toString().trim()
                if (raw.startsWith("https://") || raw.startsWith("http://")) {
                    prefs.edit().putString("server_url", raw).apply()
                    errorOverlay.visibility = View.GONE
                    webView.loadUrl(raw)
                }
            }
            .setNegativeButton("Cancel", null)
            .show()
    }

    private fun openInCustomTab(url: String) {
        val uri = try {
            Uri.parse(url)
        } catch (_: Exception) {
            return
        }
        val scheme = uri.scheme?.lowercase()
        if (scheme != "https" && scheme != "http") return

        try {
            val colors = CustomTabColorSchemeParams.Builder()
                .setToolbarColor(backgroundColor)
                .setNavigationBarColor(backgroundColor)
                .build()
            val tabs = CustomTabsIntent.Builder()
                .setDefaultColorSchemeParams(colors)
                .setShowTitle(true)
                .build()
            tabs.launchUrl(this, uri)
        } catch (_: ActivityNotFoundException) {
            openInExternalBrowser(url)
        }
    }

    private fun openInExternalBrowser(url: String) {
        try {
            val intent = Intent(Intent.ACTION_VIEW, Uri.parse(url)).apply {
                addCategory(Intent.CATEGORY_BROWSABLE)
            }
            startActivity(intent)
        } catch (_: Exception) {
            // No handler installed
        }
    }

    override fun onPause() {
        super.onPause()
        CookieManager.getInstance().flush()
    }

    override fun onDestroy() {
        val chooser = filePathCallback
        filePathCallback = null
        val audio = pendingAudioPermissionRequest
        pendingAudioPermissionRequest = null
        chooser?.onReceiveValue(null)
        audio?.deny()

        webView.onPause()
        webView.stopLoading()
        webView.removeJavascriptInterface("LyonAndroid")
        (webView.parent as? ViewGroup)?.removeView(webView)
        webView.destroy()
        super.onDestroy()
    }

    inner class AndroidJsBridge {
        @JavascriptInterface
        fun openExternalUrl(url: String?) {
            if (url.isNullOrBlank()) return
            runOnUiThread {
                openInCustomTab(url)
            }
        }
    }
}
