package lab;
import com.destroystokyo.paper.event.server.ServerTickEndEvent;
import org.bukkit.*;
import org.bukkit.entity.*;
import org.bukkit.event.*;
import org.bukkit.plugin.java.JavaPlugin;
import com.sun.management.ThreadMXBean;
import java.lang.management.ManagementFactory;
import java.util.*;
import java.util.concurrent.*;
import java.util.concurrent.locks.LockSupport;
import java.nio.file.*;
import java.io.*;
import java.sql.*;

public class IncidentLab extends JavaPlugin implements Listener {
    final ThreadMXBean bean=(ThreadMXBean) ManagementFactory.getThreadMXBean();
    final com.sun.management.OperatingSystemMXBean os=(com.sun.management.OperatingSystemMXBean)ManagementFactory.getOperatingSystemMXBean();
    final List<String> data=new ArrayList<>();
    final List<Entity> mobs=new ArrayList<>();
    final StringBuilder owners=new StringBuilder();
    int n=-121;
    long sampler=-1;
    World world;
    Connection db, writer;
    String phase;
    Object metrics;
    java.lang.reflect.Method seq;
    volatile long sink;

    public void onEnable() {
        try {
            var plugin=Bukkit.getPluginManager().getPlugin("PaperMCDash");
            var f=plugin.getClass().getDeclaredField("metrics"); f.setAccessible(true);
            metrics=f.get(plugin); seq=metrics.getClass().getDeclaredMethod("sequence"); seq.setAccessible(true);
            world=Bukkit.getWorlds().getFirst();
            world.setChunkForceLoaded(0,0,true);
            world.setChunkForceLoaded(1,0,true);
            db=DriverManager.getConnection("jdbc:sqlite:lab.db");
            writer=DriverManager.getConnection("jdbc:sqlite:lab.db");
            db.createStatement().execute("create table lab (v integer)");
            Bukkit.getPluginManager().registerEvents(this,this);
            Bukkit.getScheduler().runTaskTimer(this,this::work,1,1);
        } catch(Exception ex){throw new RuntimeException(ex);}
    }

    void stats(String point) throws Exception {
        long gc=0,count=0;
        for(var g:ManagementFactory.getGarbageCollectorMXBeans()){gc+=g.getCollectionTime();count+=g.getCollectionCount();}
        Files.writeString(Path.of("stats"),point+" "+ManagementFactory.getRuntimeMXBean().getUptime()+" "+
            os.getProcessCpuTime()+" "+bean.getTotalThreadAllocatedBytes()+" "+count+" "+gc+" "+
            (sampler<0?"0 0":bean.getThreadCpuTime(sampler)+" "+bean.getThreadAllocatedBytes(sampler))+"\n",
            StandardOpenOption.CREATE,StandardOpenOption.APPEND);
    }
    @EventHandler(priority=EventPriority.MONITOR)
    public void end(ServerTickEndEvent e) throws Exception {
        if(n>=0 && n<500) data.add(n+","+seq.invoke(metrics)+","+phase+","+e.getTickDuration()+","+owners);
        if(n==499){stats("end"); Files.write(Path.of("ticks.csv"),data);}
    }
    void work(){
        try {
            n++; owners.setLength(0);
            if(n==-20) for(Thread t:Thread.getAllStackTraces().keySet())
                if(t.getName().equals("PaperMCDash tick sampler")) sampler=t.threadId();
            if(n<0){shortTask();return;}
            if(n==0) stats("start");
            if(n>=500){if(n==610) Bukkit.shutdown(); return;}
            if(n<60) phase="idle";
            else if(n<140){phase="gameplay";play();}
            else if(n<210){phase="entities";entities();}
            else if(n<250){phase="chunks";world.getChunkAt(210+n,310);}
            else if(n<330){phase="short";for(int i=0;i<8;i++)shortTask();}
            else {
                phase="recovery";
                if(n>=480 && n<492){phase=n%2==0?"evenLag":"oddLag";if(n%2==0)evenLag();else oddLag();}
                else if(n<480 && n%6==0){
                    switch(((n-330)/6)%9){
                        case 0 -> {phase="cpuSpike";cpuSpike();}
                        case 1 -> {phase="fileWait";fileWait();}
                        case 2 -> {phase="databaseWait";databaseWait();}
                        case 3 -> {phase="monitor";monitor();}
                        case 4 -> {phase="handoff";handoff();}
                        case 5 -> {phase="park";park();}
                        case 6 -> {phase="gcPause";gcPause();}
                        case 7 -> {phase="deep";deep(72);}
                        case 8 -> {phase="onset";onset();latePhase();}
                    }
                }
            }
        } catch(Throwable ex){ex.printStackTrace(); Bukkit.shutdown();}
    }
    void play(){
        var b=world.getBlockAt(3+(n%8),75,3);
        b.setType((n/8)%2==0?Material.STONE:Material.AIR);
        world.getNearbyEntities(b.getLocation(),8,8,8);
        spin(5);
    }
    void entities(){
        if(n<150)for(int i=0;i<18;i++){
            var l=new Location(world,2+i%12,world.getHighestBlockYAt(2+i%12,n-138)+1,n-138);
            mobs.add(world.spawn(l,Cow.class));
        }
        if(n==209) mobs.forEach(Entity::remove);
    }
    void shortTask(){spin(1);}
    void cpuSpike(){spin(165);}
    void evenLag(){spin(72);}
    void oddLag(){spin(85);}
    void onset(){spin(22);}
    void latePhase(){spin(145);}
    void deep(int d){if(d==0)spin(108);else deep(d-1); sink+=d;}
    void spin(long ms){
        long end=System.nanoTime()+ms*1000000L,x=1;
        while(System.nanoTime()<end){for(int i=0;i<256;i++)x=x*31+7;}
        sink=x;
    }
    void park(){LockSupport.parkNanos(115000000);}
    void gcPause(){spin(25);System.gc();spin(35);}
    void fileWait() throws Exception {
        Thread t=Thread.ofPlatform().start(()->{
            try(var out=new FileOutputStream("delay.pipe")){Thread.sleep(115);out.write(1);}
            catch(Exception ex){throw new RuntimeException(ex);}
        });
        try(var in=new FileInputStream("delay.pipe")){if(in.read()!=1)throw new IOException();}
        t.join();
    }
    void databaseWait() throws Exception {
        writer.setAutoCommit(false);
        writer.createStatement().executeUpdate("insert into lab values(1)");
        var t=Thread.ofPlatform().start(()->{
            try{Thread.sleep(90);writer.commit();}catch(Exception ex){throw new RuntimeException(ex);}
        });
        db.createStatement().executeUpdate("insert into lab values(2)");
        t.join();writer.setAutoCommit(true);
    }
    void monitor() throws Exception {contend(0);}
    void handoff() throws Exception {contend(1);contend(2);}
    void contend(int id) throws Exception {
        var ready=new CountDownLatch(1); Object lock=new Object();
        var t=Thread.ofPlatform().start(()->{
            synchronized(lock){
                ready.countDown();
                if(id==0){ownerStart();ownerFinish();}
                if(id==1)ownerA();
                if(id==2)ownerB();
            }
        });
        if(!owners.isEmpty())owners.append("|");
        owners.append(t.threadId());ready.await();
        synchronized(lock){sink++;}
        t.join();
    }
    void ownerStart(){LockSupport.parkNanos(45000000);}
    void ownerFinish(){LockSupport.parkNanos(85000000);}
    void ownerA(){LockSupport.parkNanos(65000000);}
    void ownerB(){LockSupport.parkNanos(75000000);}
}
