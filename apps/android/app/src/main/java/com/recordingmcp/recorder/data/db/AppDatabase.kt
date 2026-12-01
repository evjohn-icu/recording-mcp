package com.recordingmcp.recorder.data.db

import android.content.Context
import androidx.room.Database
import androidx.room.Room
import androidx.room.RoomDatabase
import androidx.room.migration.Migration
import androidx.sqlite.db.SupportSQLiteDatabase
import com.recordingmcp.recorder.data.settings.SettingsStore

@Database(
    entities = [RecordingEntity::class, ChunkEntity::class],
    version = 2,
    exportSchema = true,
)
abstract class AppDatabase : RoomDatabase() {

    abstract fun recordingDao(): RecordingDao

    abstract fun chunkDao(): ChunkDao

    companion object {
        fun build(context: Context): AppDatabase {
            // Only credentials that survived unchanged from v1 may own legacy
            // rows. A newly paired device never inherits unknown old audio.
            val legacyTarget = SettingsStore(context).pairingTarget()?.legacyRecordingTarget
            return Room.databaseBuilder(context.applicationContext, AppDatabase::class.java, "recorder.db")
                .addMigrations(object : Migration(1, 2) {
                    override fun migrate(db: SupportSQLiteDatabase) {
                        db.execSQL("ALTER TABLE recordings ADD COLUMN pairingTargetId TEXT")
                        if (legacyTarget != null) {
                            db.execSQL("UPDATE recordings SET pairingTargetId = ?", arrayOf(legacyTarget))
                        }
                    }
                })
                .build()
        }
    }
}
